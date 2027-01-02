package vod

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	upstream "github.com/streamplace/muxl/go"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/captions"
	"stream.place/streamplace/pkg/captions/records"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/muxl"
	"stream.place/streamplace/pkg/placestream"
)

// VideoCaptions reads archival MUXL text first, supplementing it with imported
// and node transcript tracks. A streamer's record copy of a mastered track is
// omitted; sidecars and human corrections remain distinct choices.
type VideoCaptions struct {
	Model interface {
		GetVideoByURI(context.Context, string) (*placestream.Video, error)
		TrackBlobs(context.Context, []comatproto.RepoStrongRef) ([]string, error)
	}
	Store   blob.Store
	Records captions.VideoCaptions

	// archived holds what readMuxl decoded lately, by content CID and author.
	mu       sync.Mutex
	archived map[[2]string]*videoCaptionView
}

// maxArchived bounds the blobs whose captions are kept decoded.
const maxArchived = 256

type videoCaptionView struct {
	tracks []captions.Track
	cues   map[string][]captions.TimedCue
	// clock is the track the cues are timed against, once one was read.
	clock *MetafileTrack
}

// clip cuts the cues to a range of the original timeline of the video.
func (v *videoCaptionView) clip(cues []captions.TimedCue, startMS, endMS int64) []captions.TimedCue {
	if v.clock != nil {
		startMS, endMS = v.clock.PlayedMS(startMS), v.clock.PlayedMS(endMS)
	}
	return clipCaptionCues(cues, time.Duration(startMS)*time.Millisecond, time.Duration(endMS)*time.Millisecond)
}

func (v *videoCaptionView) setClock(t *MetafileTrack) {
	if t != nil && (v.clock == nil || (v.clock.Type != "video" && t.Type == "video")) {
		v.clock = t
	}
}

func (p *VideoCaptions) Tracks(ctx context.Context, video string) ([]captions.Track, error) {
	v, err := p.view(ctx, video, 0)
	if err != nil {
		return nil, err
	}
	return v.tracks, nil
}
func (p *VideoCaptions) Cues(ctx context.Context, video, track string) ([]captions.TimedCue, error) {
	v, err := p.view(ctx, video, 0)
	if err != nil {
		return nil, err
	}
	if cues, ok := v.cues[track]; ok {
		return cues, nil
	}
	return nil, records.ErrTrackNotFound
}

func (p *VideoCaptions) view(ctx context.Context, uri string, depth int) (*videoCaptionView, error) {
	if depth > 8 {
		return nil, fmt.Errorf("caption video source cycle")
	}
	out := &videoCaptionView{cues: map[string][]captions.TimedCue{}}
	rec, err := p.Model.GetVideoByURI(ctx, uri)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return out, nil
	}
	if p.Store != nil {
		if clip := rec.Source.MediaDefs_SourceClip; clip != nil {
			parent, err := p.view(ctx, clip.Video, depth+1)
			if err != nil {
				return nil, err
			}
			for _, track := range parent.tracks {
				if track.Origin != captions.OriginCanonical {
					continue
				}
				out.tracks = append(out.tracks, track)
				out.cues[track.ID] = parent.clip(parent.cues[track.ID], clip.Start, clip.End)
			}
		} else if src := rec.Source.MediaDefs_SourceTracks; src != nil {
			if err := p.readTracks(ctx, src.Tracks, uri, out); err != nil {
				return nil, err
			}
		} else if clip := rec.Source.MediaDefs_SourceTracksClip; clip != nil && len(clip.Tracks) > 0 {
			if err := p.readTracks(ctx, clip.Tracks, clip.Tracks[0].Uri, out); err != nil {
				return nil, err
			}
			for id, cues := range out.cues {
				out.cues[id] = out.clip(cues, clip.Start, clip.End)
			}
		}
	}
	if p.Records != nil {
		tracks, err := p.Records.Tracks(ctx, uri)
		if err != nil {
			return nil, err
		}
		for _, track := range tracks {
			cues, err := p.Records.Cues(ctx, uri, track.ID)
			if err != nil {
				return nil, err
			}
			copy := false
			for _, canonical := range out.tracks {
				if canonical.Origin == captions.OriginCanonical && strings.EqualFold(canonical.Language, track.Language) && canonical.Kind == track.Kind && canonical.Source == track.Source && canonical.Author == track.Author && captionText(out.cues[canonical.ID]) == captionText(cues) {
					copy = true
					break
				}
			}
			if copy {
				continue
			}
			out.tracks = append(out.tracks, track)
			out.cues[track.ID] = cues
		}
	}
	sort.Slice(out.tracks, func(i, j int) bool { return out.tracks[i].ID < out.tracks[j].ID })
	return out, nil
}

func (p *VideoCaptions) readTracks(ctx context.Context, tracks []comatproto.RepoStrongRef, uri string, out *videoCaptionView) error {
	blobs, err := p.Model.TrackBlobs(ctx, tracks)
	if err != nil {
		return err
	}
	for _, cid := range blobs {
		if err := p.addArchived(ctx, cid, videoAuthor(uri), out); err != nil {
			return err
		}
	}
	// They are timed on the original timeline, some of which may not play.
	if out.clock == nil || !slices.ContainsFunc(out.clock.Segments, func(seg MetafileSegment) bool { return seg.StartTicks != nil }) {
		return nil
	}
	played := func(at time.Duration) time.Duration {
		return time.Duration(out.clock.PlayedMS(at.Milliseconds())) * time.Millisecond
	}
	for id, cues := range out.cues {
		kept := cues[:0]
		for _, cue := range cues {
			if cue.Start, cue.End = played(cue.Start), played(cue.End); cue.End > cue.Start {
				kept = append(kept, cue)
			}
		}
		out.cues[id] = kept
	}
	return nil
}

// addArchived adds the captions in a blob to out. A blob that isn't on this node
// has none to add.
func (p *VideoCaptions) addArchived(ctx context.Context, cid, author string, out *videoCaptionView) error {
	key := [2]string{cid, author}
	p.mu.Lock()
	v := p.archived[key]
	p.mu.Unlock()
	if v == nil {
		v = &videoCaptionView{cues: map[string][]captions.TimedCue{}}
		if err := p.readMuxl(ctx, cid, author, v); errors.Is(err, blob.ErrNotFound) {
			return nil
		} else if err != nil {
			return err
		}
		p.mu.Lock()
		if p.archived == nil || len(p.archived) >= maxArchived {
			p.archived = map[[2]string]*videoCaptionView{}
		}
		p.archived[key] = v
		p.mu.Unlock()
	}
	out.setClock(v.clock)
	for _, track := range v.tracks {
		if _, ok := out.cues[track.ID]; !ok {
			out.tracks = append(out.tracks, track)
		}
		out.cues[track.ID] = joinCues(slices.Concat(out.cues[track.ID], v.cues[track.ID]))
	}
	return nil
}

// joinCues sorts cues, and joins the pieces of each that were cut at segments.
func joinCues(list []captions.TimedCue) []captions.TimedCue {
	sort.SliceStable(list, func(i, j int) bool { return list[i].Start < list[j].Start })
	joined := list[:0]
	for _, cue := range list {
		if len(joined) > 0 {
			last := &joined[len(joined)-1]
			if last.ID == cue.ID && last.Text == cue.Text && last.End == cue.Start {
				last.End = cue.End
				continue
			}
		}
		joined = append(joined, cue)
	}
	return joined
}

func (p *VideoCaptions) readMuxl(ctx context.Context, cid, author string, out *videoCaptionView) error {
	meta, err := readMetafile(ctx, p.Store, cid)
	if err != nil {
		return err
	}
	var reader blob.Reader
	defer func() {
		if reader != nil {
			reader.Close()
		}
	}()
	known := map[string]bool{}
	for tid, t := range meta.Tracks {
		if t.Type != "text" {
			out.setClock(&t)
			continue
		}
		id, err := strconv.ParseUint(tid, 10, 32)
		if err != nil {
			return err
		}
		if reader == nil {
			reader, err = p.Store.Open(ctx, BlobsPrefix+cid+".mp4")
			if err != nil {
				return err
			}
		}
		for _, seg := range t.Segments {
			if seg.CaptionReferenceScale == 0 {
				return fmt.Errorf("caption reference AV clock missing")
			}
			track := captions.CanonicalTrack(upstream.TextTrack{TrackID: uint32(id), Language: seg.CaptionLanguage, Label: seg.CaptionLabel}, author)
			if !known[track.ID] {
				out.tracks = append(out.tracks, track)
				known[track.ID] = true
			}
			data, err := io.ReadAll(io.NewSectionReader(reader, meta.FlatHeaderSize+seg.Offset, seg.Size))
			if err != nil {
				return err
			}
			offset := time.Duration(seg.CaptionOffsetNanos)
			baseOffset := captionTicks(seg.CaptionReferenceTicks, seg.CaptionReferenceScale)
			cues, err := muxl.RunMuxlReadTextCues(ctx, bytes.NewReader(data), uint32(id))
			if err != nil {
				return err
			}
			for _, c := range cues {
				out.cues[track.ID] = append(out.cues[track.ID], captions.TimedCue{ID: c.ID, Text: c.Text, Start: offset + time.Duration(c.Start)*time.Millisecond - baseOffset, End: offset + time.Duration(c.End)*time.Millisecond - baseOffset})
			}
		}
	}
	return nil
}

// PlayedMS is how long a video plays before atMS of its original timeline.
func (p *VideoCaptions) PlayedMS(ctx context.Context, uri string, atMS int64) (int64, error) {
	rec, err := p.Model.GetVideoByURI(ctx, uri)
	if err != nil || rec == nil || rec.Source.MediaDefs_SourceTracks == nil || p.Store == nil {
		return atMS, err
	}
	v := &videoCaptionView{cues: map[string][]captions.TimedCue{}}
	if err := p.readTracks(ctx, rec.Source.MediaDefs_SourceTracks.Tracks, uri, v); err != nil || v.clock == nil {
		return atMS, err
	}
	return v.clock.PlayedMS(atMS), nil
}

func videoAuthor(uri string) string {
	// All callers have an indexed AT URI; the authority is the signing owner.
	for i := 5; i < len(uri); i++ {
		if uri[i] == '/' {
			return uri[5:i]
		}
	}
	return ""
}

func clipCaptionCues(cues []captions.TimedCue, start, end time.Duration) []captions.TimedCue {
	var out []captions.TimedCue
	for _, cue := range cues {
		if cue.End <= start || cue.Start >= end {
			continue
		}
		cue.Start = max(cue.Start, start) - start
		cue.End = min(cue.End, end) - start
		out = append(out, cue)
	}
	return out
}

var _ captions.VideoCaptions = (*VideoCaptions)(nil)

func captionTicks(ticks uint64, scale uint32) time.Duration {
	return time.Duration(ticks/uint64(scale))*time.Second + time.Duration(ticks%uint64(scale))*time.Second/time.Duration(scale)
}

func captionText(cues []captions.TimedCue) string {
	var text strings.Builder
	for _, cue := range cues {
		for _, word := range strings.Fields(cue.Text) {
			if text.Len() > 0 {
				text.WriteByte(' ')
			}
			text.WriteString(word)
		}
	}
	return text.String()
}
