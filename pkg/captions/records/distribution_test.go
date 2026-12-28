package records

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/captions"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/ingdasl"
	"stream.place/streamplace/pkg/spid"
)

type captionPDS struct {
	calls []comatproto.RepoPutRecord_Input
}

func (p *captionPDS) Do(_ context.Context, _, _, _ string, _ map[string]any, body, out any) error {
	in := body.(comatproto.RepoPutRecord_Input)
	p.calls = append(p.calls, in)
	if len(p.calls) == 1 {
		return errors.New("temporary PDS failure")
	}
	c, err := spid.GetCID(in.Record.Val.(Record))
	if err != nil {
		return err
	}
	*out.(*comatproto.RepoPutRecord_Output) = comatproto.RepoPutRecord_Output{Uri: "at://" + in.Repo + "/" + in.Collection + "/" + in.Rkey, Cid: c.String()}
	return nil
}

func TestDistributionWriterFinalFlushPDSRetry(t *testing.T) {
	pds := &captionPDS{}
	h := newHarness(t, func(cfg *Config) {
		cfg.Publisher = &RepoPublisher{Clients: func(context.Context, string) (XRPCClient, error) { return pds, nil }}
	})
	h.w.StartSessionWithOrigin(context.Background(), streamer, t0, true)
	cue := captions.Cue{ID: "gop", Text: "A continuing cue", Start: t0.Add(time.Second), End: t0.Add(2 * time.Second), Final: true}
	h.hub.PublishCanonical(streamer, autoTrack, cue)
	cue.Start = t0.Add(2 * time.Second)
	cue.End = t0.Add(3 * time.Second)
	h.hub.PublishCanonical(streamer, autoTrack, cue)
	h.w.StopSession(streamer)
	require.Len(t, pds.calls, 3, "the chunk twice, then its transcript")
	require.Equal(t, pds.calls[0].Rkey, pds.calls[1].Rkey, "a retry overwrites, rather than duplicating")
	rec := pds.calls[1].Record.Val.(*ingdasl.TamlChunk)
	require.Equal(t, streamer, pds.calls[1].Repo)
	require.Equal(t, "ing.dasl.taml.chunk", pds.calls[1].Collection)
	require.Equal(t, "ing.dasl.taml.transcript", pds.calls[2].Collection)
	require.Equal(t, int64(1000), rec.StartMs)
	words := decode(rec)
	require.Equal(t, int64(3000), words[len(words)-1].EndMs)
}

func TestDistributionRelayWritesOnlyOwnSidecar(t *testing.T) {
	h := newHarness(t, nil)
	h.w.StartSessionWithOrigin(context.Background(), streamer, t0, false)
	say(h, autoTrack, "canonical", 0, "must not write streamer repo")
	own := captions.Track{ID: "sidecar-auto-en", Language: "en", Kind: captions.KindCaptions, Source: captions.SourceAuto, Origin: captions.OriginSidecar, Author: nodeDID}
	say(h, own, "own", 1000, "node speech")
	upstream := own
	upstream.ID = "upstream"
	upstream.Author = "did:web:upstream.example"
	say(h, upstream, "other", 2000, "must not copy upstream records")
	h.w.StopSession(streamer)
	calls := h.repos.snapshot()
	require.Len(t, calls, 2, "the node's chunk and its transcript")
	for _, c := range calls {
		require.Equal(t, Target{Repo: nodeDID, Node: true}, c.target)
	}
	require.Equal(t, "node speech", calls[0].chunk().Text)
}

func TestDistributionWriterKeepsActiveCanonicalCueAcrossFlush(t *testing.T) {
	h := newHarness(t, nil)
	h.now = t0.Add(2 * time.Second)
	h.w.StartSessionWithOrigin(context.Background(), streamer, t0, true)
	cue := captions.Cue{ID: "continuing", Text: "Continuing speech", Start: t0.Add(time.Second), End: t0.Add(2 * time.Second), Final: true}
	h.hub.PublishCanonical(streamer, autoTrack, cue)
	h.buffered(streamer, 2)
	h.flushed()
	require.Empty(t, h.repos.snapshot(), "the newest canonical fragment can still extend")
	cue.Start = t0.Add(2 * time.Second)
	cue.End = t0.Add(3 * time.Second)
	h.hub.PublishCanonical(streamer, autoTrack, cue)
	h.w.StopSession(streamer)
	calls := only(h.repos.snapshot(), constants.TAML_CHUNK)
	require.Len(t, calls, 1)
	words := decode(calls[0].chunk())
	require.Equal(t, int64(3000), words[len(words)-1].EndMs, "a flush boundary must not truncate a canonical cue")
}

func TestDistributionWriterSettlesCanonicalCueAfterSilence(t *testing.T) {
	h := newHarness(t, nil)
	h.now = t0.Add(time.Second)
	h.w.StartSessionWithOrigin(context.Background(), streamer, t0, true)
	cue := captions.Cue{ID: "last", Text: "Last speech", Start: t0, End: t0.Add(time.Second), Final: true}
	h.hub.PublishCanonical(streamer, autoTrack, cue)
	h.buffered(streamer, 2)
	h.flushed()
	require.Empty(t, h.repos.snapshot())
	h.advance(DefaultFlushInterval)
	h.flushed()
	calls := h.repos.snapshot()
	require.Len(t, calls, 2, "silence must not indefinitely defer the last canonical cue")
	require.Equal(t, "Last speech", calls[0].chunk().Text)
	h.w.StopSession(streamer)
	require.Len(t, only(h.repos.snapshot(), constants.TAML_CHUNK), 1, "session flush does not duplicate the settled cue")
}
