package records

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"stream.place/streamplace/pkg/captions"
	"stream.place/streamplace/pkg/captions/transcript"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/ingdasl"
	"stream.place/streamplace/pkg/model"
)

// Redact removes the words spoken in [from, to) from the live captions of a
// streamer, and from the transcripts of the given livestreams.
func (w *Writer) Redact(ctx context.Context, streamer string, livestreams []string, from, to time.Time) error {
	w.cfg.Hub.Redact(streamer, from, to)
	s := w.session(streamer)
	if s != nil {
		s.flushing.Lock()
		defer s.flushing.Unlock()
		s.cut(from, to)
	}
	var errs []error
	for _, uri := range livestreams {
		refs, err := w.Rewrite(ctx, streamer, uri, nil, from.UnixMilli(), to.UnixMilli(), false)
		errs = append(errs, err)
		if s != nil {
			s.relink(refs)
		}
	}
	return errors.Join(errs...)
}

// cut drops the words spoken in [from, to) that the session has taken in, and
// the copies of records made from them. The caller holds s.flushing.
func (s *session) cut(from, to time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cuts = append(s.cuts, [2]time.Time{from, to})
	fromMs, toMs := from.Sub(s.mediaStart).Milliseconds(), to.Sub(s.mediaStart).Milliseconds()
	for _, tb := range s.tracks {
		for id, cue := range tb.pending {
			if cue.Start.Before(to) && cue.End.After(from) {
				delete(tb.pending, id)
			}
		}
		coarse := tb.track.Source != captions.SourceAuto
		tb.words = cutWords(tb.words, fromMs, toMs, coarse)
		if tb.chain != nil {
			tb.chain.open = cutWords(tb.chain.open, fromMs, toMs, coarse)
			tb.queue, tb.stale = nil, true
		}
	}
}

// relink makes the session list the chunks that took the place of others: none
// where refs has nil.
func (s *session) relink(refs map[string]*comatproto.RepoStrongRef) {
	for _, tb := range s.tracks {
		if tb.chain == nil {
			continue
		}
		var chunks []comatproto.RepoStrongRef
		for _, ref := range tb.chain.chunks {
			if now, changed := refs[ref.Uri]; !changed {
				chunks = append(chunks, ref)
			} else if now != nil {
				chunks = append(chunks, *now)
			}
		}
		tb.chain.chunks = chunks
	}
}

// cutWords drops the words that overlap [fromMs, toMs). With coarse timings the
// words up to the nearest pause on either side go too, since any of them could
// have been spoken then.
func cutWords(words []transcript.Word, fromMs, toMs int64, coarse bool) []transcript.Word {
	hit := func(w transcript.Word) bool { return w.StartMs < toMs && w.EndMs > fromMs }
	if !coarse {
		return slices.DeleteFunc(slices.Clone(words), hit)
	}
	var out []transcript.Word
	for start := 0; start < len(words); {
		end := start + 1
		for end < len(words) && words[end].StartMs <= words[end-1].EndMs {
			end++
		}
		if !slices.ContainsFunc(words[start:end], hit) {
			out = append(out, words[start:end]...)
		}
		start = end
	}
	return out
}

// Rewrite brings the transcripts of media up to date with its audio, in every
// repo this node can write to: the streamer's and its own. The words that
// overlap [fromMs, toMs) of the media's timeline go, if there are any such
// times, and those after it move up when shorten says that the media lost the
// whole range. A transcript of the track audio names gets its latest record.
//
// Records are rewritten in place, earlier versions included, so nothing with
// the words in it stays behind. It returns what became of each record that
// changed: nil for one that had nothing left in it and was deleted.
func (w *Writer) Rewrite(ctx context.Context, streamer, media string, audio *comatproto.RepoStrongRef, fromMs, toMs int64, shorten bool) (map[string]*comatproto.RepoStrongRef, error) {
	refs := map[string]*comatproto.RepoStrongRef{}
	rows, err := w.cfg.Index.GetTamlTranscriptsByMedia(ctx, media)
	if err != nil {
		return refs, err
	}
	for _, row := range rows {
		target := Target{Repo: row.RepoDID, Node: row.RepoDID == w.cfg.NodeDID}
		if !target.Node && row.RepoDID != streamer {
			continue
		}
		if err := w.rewrite(ctx, target, row, audio, fromMs, toMs, shorten, refs); err != nil {
			return refs, err
		}
	}
	return refs, nil
}

func (w *Writer) rewrite(ctx context.Context, target Target, row *model.TamlTranscript, audio *comatproto.RepoStrongRef, fromMs, toMs int64, shorten bool, refs map[string]*comatproto.RepoStrongRef) error {
	rec, err := row.ToRecord()
	if err != nil {
		return err
	}
	changed := false
	if fromMs < toMs {
		if err := w.cutChunks(ctx, target, &rec, fromMs, toMs, shorten, refs); err != nil {
			return err
		}
	}
	chunks := rec.Chunks[:0:0]
	for _, ref := range rec.Chunks {
		if now, ok := refs[ref.Uri]; ok {
			changed = changed || now == nil || now.Cid != ref.Cid
			if now == nil {
				continue
			}
			ref = *now
		}
		chunks = append(chunks, ref)
	}
	rec.Chunks = chunks
	if h := rec.Media.TamlTranscript_HostedMedia; h != nil && audio != nil && h.Audio != nil && h.Audio.Uri == audio.Uri && h.Audio.Cid != audio.Cid {
		h.Audio, changed = audio, true
	}
	for _, from := range []**comatproto.RepoStrongRef{&rec.DerivedFrom, &rec.TranslatedFrom} {
		if *from == nil {
			continue
		}
		if now, ok := refs[(*from).Uri]; ok {
			*from, changed = now, true
		}
	}
	if !changed {
		return nil
	}
	if len(rec.Chunks) == 0 {
		refs[row.URI] = nil
		return w.remove(ctx, target, constants.TAML_TRANSCRIPT, row.URI)
	}
	ref, err := w.publish(ctx, target, constants.TAML_TRANSCRIPT, row.RKey, &rec)
	refs[row.URI] = &ref
	return err
}

// cutChunks rewrites the chunks of rec that [fromMs, toMs) changes, and notes in refs what became of them.
func (w *Writer) cutChunks(ctx context.Context, target Target, rec *ingdasl.TamlTranscript, fromMs, toMs int64, shorten bool, refs map[string]*comatproto.RepoStrongRef) error {
	uris := make([]string, 0, len(rec.Chunks))
	for _, ref := range rec.Chunks {
		if _, done := refs[ref.Uri]; !done {
			uris = append(uris, ref.Uri)
		}
	}
	rows, err := w.cfg.Index.GetTamlChunks(ctx, uris)
	if err != nil {
		return err
	}
	if rec.OriginMs != nil {
		fromMs, toMs = fromMs-*rec.OriginMs, toMs-*rec.OriginMs
	}
	coarse := rec.Provenance != nil && rec.Provenance.TimingGranularity != nil && *rec.Provenance.TimingGranularity != "word"
	for _, row := range rows {
		chunk, err := row.ToRecord()
		if err != nil {
			return err
		}
		if row.RepoDID != target.Repo {
			continue
		}
		words := transcript.Decode(transcript.Compact{Text: chunk.Text, StartMs: chunk.StartMs, Timings: chunk.Timings, TokenLengths: chunk.TokenLengths})
		kept := cutWords(words, fromMs, toMs, coarse)
		if len(kept) == len(words) && (!shorten || len(words) == 0 || words[len(words)-1].EndMs <= fromMs) {
			continue
		}
		if len(kept) == 0 {
			refs[row.URI] = nil
			if err := w.remove(ctx, target, constants.TAML_CHUNK, row.URI); err != nil {
				return err
			}
			continue
		}
		for i := range kept {
			if shorten && kept[i].StartMs >= fromMs {
				kept[i].StartMs, kept[i].EndMs = kept[i].StartMs-(toMs-fromMs), kept[i].EndMs-(toMs-fromMs)
			}
		}
		var compact transcript.Compact
		if len(chunk.TokenLengths) > 0 {
			compact = transcript.EncodeAuthored(kept)
		} else {
			compact = transcript.Encode(kept)
		}
		// Facets mark ranges of the text as it was.
		now := chunkRecord(chunk.Transcript, compact, chunk.CreatedAt)
		ref, err := w.publish(ctx, target, constants.TAML_CHUNK, syntax.ATURI(row.URI).RecordKey().String(), now)
		if err != nil {
			return err
		}
		refs[row.URI] = &ref
	}
	return nil
}

func (w *Writer) remove(ctx context.Context, target Target, collection, uri string) error {
	if err := w.cfg.Publisher.Delete(ctx, target, collection, syntax.ATURI(uri).RecordKey().String()); err != nil {
		return err
	}
	return w.cfg.Index.DeleteTamlRecord(ctx, uri)
}
