package records

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"stream.place/streamplace/pkg/captions"
	"stream.place/streamplace/pkg/captions/transcript"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/ingdasl"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/spid"
)

// PublishClip writes a transcript of just the clip that starts at start, for
// each live caption track of the streamer, in the repo that track's live
// transcript would go to. video is the clip's record, and audio its audio
// track's. A track that can't be written is left out.
func (w *Writer) PublishClip(ctx context.Context, streamer, video string, audio *comatproto.RepoStrongRef, start time.Time, length time.Duration) []comatproto.RepoStrongRef {
	created := w.cfg.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	var out []comatproto.RepoStrongRef
	for _, track := range w.cfg.Hub.Tracks(streamer) {
		target, ok := targetFor(w.cfg.NodeDID, streamer, track)
		if !ok {
			continue
		}
		var words []transcript.Word
		for _, cue := range w.cfg.Hub.Cues(streamer, track.ID, start, start.Add(length)) {
			if cue.Final {
				words = append(words, transcript.WordsFromCue(start, cue)...)
			}
		}
		words = shiftWords(words, 0, length.Milliseconds())
		if len(words) == 0 {
			continue
		}
		sort.SliceStable(words, func(i, j int) bool { return words[i].StartMs < words[j].StartMs })
		ref, err := w.publishTranscript(ctx, target, track, hostedMedia(video, audio), words, created)
		if err != nil {
			log.Warn(ctx, "failed to publish a clip's transcript", "track", track.ID, "error", err)
			continue
		}
		out = append(out, ref)
	}
	return out
}

func (w *Writer) publishTranscript(ctx context.Context, target Target, track captions.Track, media ingdasl.TamlTranscript_Media, words []transcript.Word, created string) (comatproto.RepoStrongRef, error) {
	rkey := spid.TIDClock.Next().String()
	uri := recordURI(target.Repo, constants.TAML_TRANSCRIPT, rkey)
	rec := &ingdasl.TamlTranscript{
		LexiconTypeID: constants.TAML_TRANSCRIPT,
		Media:         media,
		Language:      languageOf(track),
		Provenance:    provenance(track, w.cfg.NodeDID, true),
		CreatedAt:     created,
	}
	for i, compact := range transcript.Chunk(words, w.cfg.Chunking) {
		ref, err := w.publish(ctx, target, constants.TAML_CHUNK, fmt.Sprintf("%s-%d", rkey, i+1), chunkRecord(uri, compact, created))
		if err != nil {
			return ref, err
		}
		rec.Chunks = append(rec.Chunks, ref)
	}
	return w.publish(ctx, target, constants.TAML_TRANSCRIPT, rkey, rec)
}

// publish writes a record and takes it into the index.
func (w *Writer) publish(ctx context.Context, target Target, collection, rkey string, rec Record) (comatproto.RepoStrongRef, error) {
	ref, err := strongRef(recordURI(target.Repo, collection, rkey), rec)
	if err != nil {
		return ref, err
	}
	cid, err := w.cfg.Publisher.Publish(ctx, target, collection, rkey, rec)
	if err != nil {
		return ref, err
	}
	if cid != ref.Cid {
		// Transcripts list their chunks by the CID computed here.
		log.Error(ctx, "the PDS gave a caption record another CID", "uri", ref.Uri, "want", ref.Cid, "got", cid)
	}
	log.Log(ctx, "wrote caption record", "uri", ref.Uri)
	if w.cfg.Index == nil {
		return ref, nil
	}
	switch rec := rec.(type) {
	case *ingdasl.TamlTranscript:
		err = w.cfg.Index.UpsertTamlTranscript(ctx, *rec, syntax.ATURI(ref.Uri))
	case *ingdasl.TamlChunk:
		err = w.cfg.Index.UpsertTamlChunk(ctx, *rec, syntax.ATURI(ref.Uri))
	}
	if err != nil {
		log.Warn(ctx, "failed to index caption record", "uri", ref.Uri, "error", err)
	}
	return ref, nil
}

func languageOf(track captions.Track) string {
	if track.Language == "" {
		return "und"
	}
	return track.Language
}
