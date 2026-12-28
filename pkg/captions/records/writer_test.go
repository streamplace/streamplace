package records

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/captions"
	"stream.place/streamplace/pkg/captions/transcript"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/ingdasl"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/spid"
)

const (
	streamer = "did:plc:streamer"
	nodeDID  = "did:web:node.example"
)

var t0 = time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)

type publishCall struct {
	target     Target
	collection string
	rkey       string
	rec        Record
}

func (c publishCall) uri() string { return recordURI(c.target.Repo, c.collection, c.rkey) }

func (c publishCall) chunk() *ingdasl.TamlChunk {
	chunk, _ := c.rec.(*ingdasl.TamlChunk)
	return chunk
}

func (c publishCall) transcript() *ingdasl.TamlTranscript {
	tr, _ := c.rec.(*ingdasl.TamlTranscript)
	return tr
}

// only keeps the calls of one collection.
func only(calls []publishCall, collection string) []publishCall {
	var out []publishCall
	for _, c := range calls {
		if c.collection == collection {
			out = append(out, c)
		}
	}
	return out
}

// fakeRepos stands in for the PDS and the server repo.
type fakeRepos struct {
	mu    sync.Mutex
	calls []publishCall
	// deleted lists the records that were deleted, by URI.
	deleted []string
	// fail, when set, decides the error of each call by its 0-based index.
	fail func(i int) error
	// block, when set, holds every call until it is closed.
	block chan struct{}
}

func (f *fakeRepos) Publish(ctx context.Context, target Target, collection, rkey string, rec Record) (string, error) {
	if f.block != nil {
		<-f.block
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	i := len(f.calls)
	f.calls = append(f.calls, publishCall{target, collection, rkey, rec})
	if f.fail != nil {
		if err := f.fail(i); err != nil {
			return "", err
		}
	}
	c, err := spid.GetCID(rec)
	if err != nil {
		return "", err
	}
	return c.String(), nil
}

func (f *fakeRepos) Delete(_ context.Context, target Target, collection, rkey string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, recordURI(target.Repo, collection, rkey))
	return nil
}

func (f *fakeRepos) snapshot() []publishCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]publishCall(nil), f.calls...)
}

// written returns the calls that succeeded: the records that exist.
func (f *fakeRepos) written() []publishCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []publishCall
	for i, c := range f.calls {
		if f.fail == nil || f.fail(i) == nil {
			out = append(out, c)
		}
	}
	return out
}

type harness struct {
	t     *testing.T
	hub   *captions.Hub
	repos *fakeRepos
	w     *Writer
	now   time.Time
	nowMu sync.Mutex
}

func (h *harness) clock() time.Time {
	h.nowMu.Lock()
	defer h.nowMu.Unlock()
	return h.now
}

func (h *harness) advance(d time.Duration) {
	h.nowMu.Lock()
	defer h.nowMu.Unlock()
	h.now = h.now.Add(d)
}

func newHarness(t *testing.T, mutate func(*Config)) *harness {
	t.Helper()
	h := &harness{t: t, hub: captions.NewHub(0), repos: &fakeRepos{}, now: t0.Add(time.Hour)}
	cfg := Config{
		Hub:     h.hub,
		NodeDID: nodeDID,
		Subject: func(context.Context, string, time.Time) (comatproto.RepoStrongRef, error) {
			return comatproto.RepoStrongRef{LexiconTypeID: "com.atproto.repo.strongRef", Uri: "at://" + streamer + "/place.stream.livestream/3abc", Cid: "bafylive"}, nil
		},
		Publisher:   h.repos,
		Tick:        make(chan time.Time), // never fires; see flushed
		Now:         h.clock,
		RetryDelay:  time.Millisecond,
		StopTimeout: 5 * time.Second,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	w, err := NewWriter(cfg)
	require.NoError(t, err)
	h.w = w
	t.Cleanup(w.Stop)
	return h
}

// flushed runs one flush of the streamer's session to completion. Sessions
// flush only here and when they end: one flushing on its own could take in,
// between a test's say and buffered, the words the test is waiting for.
func (h *harness) flushed() {
	h.t.Helper()
	h.w.mu.Lock()
	s := h.w.sessions[streamer]
	h.w.mu.Unlock()
	require.NotNil(h.t, s, "no session to flush")
	s.flush(context.Background(), false)
}

// buffered waits until the session has taken in n words, so a flush sees them.
func (h *harness) buffered(streamer string, n int) {
	h.t.Helper()
	require.Eventually(h.t, func() bool {
		h.w.mu.Lock()
		s := h.w.sessions[streamer]
		h.w.mu.Unlock()
		if s == nil {
			return false
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		total := 0
		for _, tb := range s.tracks {
			total += len(tb.words)
			for _, cue := range tb.pending {
				total += len(transcript.WordsFromCue(s.mediaStart, cue))
			}
		}
		return total >= n
	}, 5*time.Second, time.Millisecond)
}

var autoTrack = captions.Track{
	ID: "canonical-auto-en", Language: "en", Kind: captions.KindCaptions,
	Source: captions.SourceAuto, Origin: captions.OriginCanonical, Model: "whisper-base-q5_1",
}

// say publishes a final cue of words, 300ms each, starting offsetMs after t0.
func say(h *harness, track captions.Track, id string, offsetMs int64, words ...string) {
	cue := captions.Cue{ID: id, Final: true, Start: t0.Add(ms(offsetMs))}
	at := offsetMs
	for _, w := range words {
		cue.Words = append(cue.Words, captions.Word{Text: w, Start: t0.Add(ms(at)), End: t0.Add(ms(at + 300))})
		at += 300
	}
	cue.End = t0.Add(ms(at))
	cue.Text = fmt.Sprint(words)
	h.hub.Publish(streamer, track, cue)
}

func ms(n int64) time.Duration { return time.Duration(n) * time.Millisecond }

func decode(rec *ingdasl.TamlChunk) []transcript.Word {
	return transcript.Decode(transcript.Compact{Text: rec.Text, StartMs: rec.StartMs, Timings: rec.Timings, TokenLengths: rec.TokenLengths})
}

func TestWriterGrowsOneChunkInPlace(t *testing.T) {
	h := newHarness(t, nil)
	h.w.StartSession(context.Background(), streamer, t0)

	say(h, autoTrack, "c1", 1000, "hello", "there")
	// An interim cue is not part of the transcript.
	h.hub.Publish(streamer, autoTrack, captions.Cue{ID: "c2", Start: t0.Add(ms(2000)), End: t0.Add(ms(2500)), Text: "still talk", Words: []captions.Word{{Text: "still", Start: t0.Add(ms(2000)), End: t0.Add(ms(2300))}}})
	say(h, autoTrack, "c3", 5000, "general", "kenobi")
	h.buffered(streamer, 4)

	require.Empty(t, h.repos.snapshot(), "nothing is written between flushes")

	h.flushed()
	calls := h.repos.snapshot()
	require.Len(t, calls, 2, "the chunk, then the transcript listing it")
	chunk := calls[0].chunk()
	require.Equal(t, constants.TAML_CHUNK, calls[0].collection)
	require.Equal(t, "hello there general kenobi", chunk.Text)
	require.Equal(t, int64(1000), chunk.StartMs)
	require.Equal(t, []int64{300, 300, -3400, 300, 300}, chunk.Timings)
	require.Nil(t, chunk.TokenLengths)
	require.Equal(t, calls[1].uri(), chunk.Transcript)
	require.Equal(t, mustRKey(t, chunk.Transcript)+"-1", calls[0].rkey)
	require.NotEmpty(t, chunk.CreatedAt)

	h.flushed()
	require.Len(t, h.repos.snapshot(), 2, "a flush with nothing new writes nothing")

	say(h, autoTrack, "c4", 7000, "later")
	h.buffered(streamer, 1)
	h.flushed()
	calls = h.repos.snapshot()
	require.Len(t, calls, 4)
	require.Equal(t, "hello there general kenobi later", calls[2].chunk().Text)
	require.Equal(t, []string{calls[0].uri(), calls[1].uri()}, []string{calls[2].uri(), calls[3].uri()}, "the same two records are rewritten")

	first := calls[3].transcript()
	require.Equal(t, []string{calls[2].uri()}, []string{first.Chunks[0].Uri})
	c, err := spid.GetCID(calls[2].rec)
	require.NoError(t, err)
	require.Equal(t, c.String(), first.Chunks[0].Cid, "listed by the CID the rewritten chunk has")
	require.Equal(t, calls[1].transcript().CreatedAt, first.CreatedAt)
	require.Nil(t, first.DerivedFrom)
	require.Equal(t, "en", first.Language)
	require.Equal(t, t0.UnixMilli(), *first.OriginMs)
	media := first.Media.TamlTranscript_HostedMedia
	require.NotNil(t, media)
	require.Equal(t, "at://"+streamer+"/place.stream.livestream/3abc", media.Record)
	p := first.Provenance
	require.Equal(t, "automatic", *p.Method)
	require.Equal(t, "whisper-base-q5_1", *p.Engine)
	require.Equal(t, nodeDID, *p.Producer.Did)
	require.True(t, *p.Live)
}

func mustRKey(t *testing.T, uri string) string {
	u, err := syntax.ParseATURI(uri)
	require.NoError(t, err)
	return u.RecordKey().String()
}

func TestWriterStartsANewChunkWhenOneIsLongEnough(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Chunking.TargetSpan = time.Minute })
	h.w.StartSession(context.Background(), streamer, t0)
	say(h, autoTrack, "c1", 0, "one")
	say(h, autoTrack, "c2", 61_000, "two.")
	say(h, autoTrack, "c3", 62_000, "three")
	h.buffered(streamer, 3)
	h.flushed()
	say(h, autoTrack, "c4", 63_000, "four")
	h.buffered(streamer, 1)
	h.flushed()

	calls := h.repos.snapshot()
	require.Len(t, calls, 5)
	require.Equal(t, "one two.", calls[0].chunk().Text)
	require.Equal(t, "three", calls[1].chunk().Text)
	require.Equal(t, "three four", calls[3].chunk().Text, "only the last chunk grows")
	require.Equal(t, calls[1].uri(), calls[3].uri())
	require.Equal(t, int64(62_000), calls[3].chunk().StartMs, "startMs always counts from originMs, not from the previous chunk")
	latest := calls[4].transcript()
	require.Equal(t, []string{calls[0].uri(), calls[3].uri()}, []string{latest.Chunks[0].Uri, latest.Chunks[1].Uri})
	require.Equal(t, calls[2].transcript().Chunks[0], latest.Chunks[0])
	require.NotEqual(t, calls[2].transcript().Chunks[1].Cid, latest.Chunks[1].Cid)
}

func TestWriterFlushesTheRestWhenTheSessionEnds(t *testing.T) {
	h := newHarness(t, nil)
	h.w.StartSession(context.Background(), streamer, t0)
	say(h, autoTrack, "c1", 0, "first")
	h.buffered(streamer, 1)
	h.flushed()
	say(h, autoTrack, "c2", 2000, "goodbye")
	h.buffered(streamer, 1)

	h.w.StopSession(streamer) // returns once the last record is written
	calls := h.repos.snapshot()
	require.Len(t, calls, 4)
	require.Equal(t, "first goodbye", calls[2].chunk().Text)
	require.Len(t, calls[3].transcript().Chunks, 1)

	h.w.StopSession(streamer) // already over: nothing happens
	require.Len(t, h.repos.snapshot(), 4)
}

func TestWriterEndFlushTakesCuesStillQueuedOnTheHub(t *testing.T) {
	h := newHarness(t, nil)
	h.w.StartSession(context.Background(), streamer, t0)
	for i := range 50 {
		say(h, autoTrack, fmt.Sprintf("c%d", i), int64(i)*1000, "word")
	}
	h.w.StopSession(streamer)
	calls := only(h.repos.snapshot(), constants.TAML_CHUNK)
	require.Len(t, calls, 1)
	require.Len(t, decode(calls[0].chunk()), 50)
}

func TestWriterContextEndFlushesToo(t *testing.T) {
	h := newHarness(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	h.w.StartSession(ctx, streamer, t0)
	say(h, autoTrack, "c1", 0, "bye")
	h.buffered(streamer, 1)
	cancel()
	require.Eventually(t, func() bool { return len(h.repos.snapshot()) == 2 }, 5*time.Second, time.Millisecond)
}

func TestWriterRepoChoice(t *testing.T) {
	tests := []struct {
		name      string
		track     captions.Track
		want      Target
		writes    bool
		recSource string
	}{
		{
			name:   "canonical auto captions go to the streamer's repo",
			track:  captions.Track{ID: "a", Language: "en", Source: captions.SourceAuto, Origin: captions.OriginCanonical},
			want:   Target{Repo: streamer},
			writes: true,
		},
		{
			name:   "canonical ingest captions go to the streamer's repo",
			track:  captions.Track{ID: "b", Language: "en", Source: captions.SourceIngest, Origin: captions.OriginCanonical, Author: streamer},
			want:   Target{Repo: streamer},
			writes: true,
		},
		{
			name:   "sidecar captions go to the node's server repo",
			track:  captions.Track{ID: "c", Language: "en", Source: captions.SourceAuto, Origin: captions.OriginSidecar},
			want:   Target{Repo: nodeDID, Node: true},
			writes: true,
		},
		{
			name:   "sidecar captions this node authored explicitly",
			track:  captions.Track{ID: "d", Language: "en", Source: captions.SourceAuto, Origin: captions.OriginSidecar, Author: nodeDID},
			want:   Target{Repo: nodeDID, Node: true},
			writes: true,
		},
		{name: "local captions are not written", track: captions.Track{ID: "e", Language: "en", Origin: captions.OriginLocal}},
		{name: "tracks read from records are not written back", track: captions.Track{ID: "f", Language: "en", Origin: captions.OriginRecord}},
		{name: "another node's sidecar is not ours to write", track: captions.Track{ID: "g", Language: "en", Source: captions.SourceAuto, Origin: captions.OriginSidecar, Author: "did:web:other.example"}},
		{name: "a canonical auto track by someone else is a pass-through", track: captions.Track{ID: "h", Language: "en", Source: captions.SourceAuto, Origin: captions.OriginCanonical, Author: "did:plc:someoneelse"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, nil)
			h.w.StartSession(context.Background(), streamer, t0)
			say(h, tt.track, "c1", 0, "hi")
			h.w.StopSession(streamer)
			calls := h.repos.snapshot()
			if !tt.writes {
				require.Empty(t, calls)
				return
			}
			require.Len(t, calls, 2, "a chunk and its transcript")
			for _, c := range calls {
				require.Equal(t, tt.want, c.target)
			}
		})
	}
}

func TestWriterPersistsCanonicalNodeAuthoredAutoTrackInStreamerRepo(t *testing.T) {
	h := newHarness(t, nil)
	track := autoTrack
	track.Author = nodeDID

	h.w.StartSession(context.Background(), streamer, t0)
	say(h, track, "c1", 0, "generated", "here")
	h.w.StopSession(streamer)

	versions := only(h.repos.snapshot(), constants.TAML_TRANSCRIPT)
	require.Len(t, versions, 1)
	require.Equal(t, Target{Repo: streamer}, versions[0].target)
	require.Equal(t, nodeDID, *versions[0].transcript().Provenance.Producer.Did)
}

func TestWriterTracksAreSeparateRecords(t *testing.T) {
	h := newHarness(t, nil)
	h.w.StartSession(context.Background(), streamer, t0)
	spanish := autoTrack
	spanish.ID, spanish.Language = "canonical-auto-es", "es"
	sidecar := captions.Track{ID: "sidecar-auto-en", Language: "en", Source: captions.SourceAuto, Origin: captions.OriginSidecar}
	say(h, autoTrack, "c1", 0, "hello")
	say(h, spanish, "c1", 0, "hola")
	say(h, sidecar, "c1", 0, "hello")
	h.buffered(streamer, 3)
	h.w.StopSession(streamer)

	calls := h.repos.snapshot()
	text := map[string]string{}
	for _, c := range only(calls, constants.TAML_CHUNK) {
		text[c.uri()] = c.chunk().Text
	}
	byTarget := map[Target]map[string]string{}
	for _, c := range only(calls, constants.TAML_TRANSCRIPT) {
		if byTarget[c.target] == nil {
			byTarget[c.target] = map[string]string{}
		}
		tr := c.transcript()
		require.Len(t, tr.Chunks, 1)
		byTarget[c.target][tr.Language] = text[tr.Chunks[0].Uri]
	}
	require.Equal(t, map[Target]map[string]string{
		{Repo: streamer}:            {"en": "hello", "es": "hola"},
		{Repo: nodeDID, Node: true}: {"en": "hello"},
	}, byTarget)
}

func TestWriterRetriesAFailedWriteWithItsLatestCopy(t *testing.T) {
	h := newHarness(t, nil)
	h.repos.fail = func(i int) error {
		if i == 0 {
			return errors.New("pds is down")
		}
		return nil
	}
	h.w.StartSession(context.Background(), streamer, t0)
	say(h, autoTrack, "c1", 0, "keep", "me")
	h.buffered(streamer, 2)

	h.flushed()
	require.Len(t, h.repos.snapshot(), 1, "one failed attempt")
	require.Empty(t, h.repos.written())

	// Inside the backoff nothing is attempted, and new words wait with the old.
	say(h, autoTrack, "c2", 1000, "and", "me")
	h.buffered(streamer, 2)
	h.advance(time.Second)
	h.flushed()
	require.Len(t, h.repos.snapshot(), 1)

	h.advance(10 * time.Second)
	h.flushed()
	calls := h.repos.snapshot()
	require.Len(t, calls, 3, "one chunk and one transcript, not a backlog of copies")
	require.Equal(t, calls[0].uri(), calls[1].uri())
	require.Equal(t, "keep me and me", calls[1].chunk().Text)
	require.Len(t, h.repos.written(), 2)
}

func TestWriterBackoffGrowsAndResets(t *testing.T) {
	h := newHarness(t, nil)
	h.repos.fail = func(i int) error {
		if i < 3 {
			return errors.New("nope")
		}
		return nil
	}
	h.w.StartSession(context.Background(), streamer, t0)
	say(h, autoTrack, "c1", 0, "x")
	h.buffered(streamer, 1)

	h.flushed()
	h.advance(5 * time.Second) // first wait is 5s
	h.flushed()
	require.Len(t, h.repos.snapshot(), 2)
	h.advance(5 * time.Second) // second wait is 10s, so 5s is not enough
	h.flushed()
	require.Len(t, h.repos.snapshot(), 2)
	h.advance(5 * time.Second)
	h.flushed()
	require.Len(t, h.repos.snapshot(), 3)
	h.advance(20 * time.Second)
	h.flushed()
	require.Len(t, h.repos.snapshot(), 5)
	require.Len(t, h.repos.written(), 2)

	// After a success the next failure starts over at the shortest wait.
	h.repos.fail = func(i int) error {
		if i == 5 {
			return errors.New("again")
		}
		return nil
	}
	say(h, autoTrack, "c2", 5000, "y")
	h.buffered(streamer, 1)
	h.flushed()
	require.Len(t, h.repos.snapshot(), 6)
	h.advance(5 * time.Second)
	h.flushed()
	require.Len(t, h.repos.snapshot(), 8)
}

func TestWriterWaitsOutARateLimit(t *testing.T) {
	h := newHarness(t, nil)
	reset := h.clock().Add(90 * time.Second)
	h.repos.fail = func(i int) error {
		if i == 0 {
			return echo.NewHTTPError(http.StatusTooManyRequests, fmt.Sprintf("http 429 from upstream (will reset at %s)", reset.Format(time.RFC3339)))
		}
		return nil
	}
	h.w.StartSession(context.Background(), streamer, t0)
	say(h, autoTrack, "c1", 0, "x")
	h.buffered(streamer, 1)

	h.flushed()
	h.advance(60 * time.Second) // the generic backoff would have elapsed; the limit has not
	h.flushed()
	require.Len(t, h.repos.snapshot(), 1)
	h.advance(31 * time.Second)
	h.flushed()
	require.Len(t, h.repos.written(), 2)
}

func TestWriterLivestreamSubjects(t *testing.T) {
	for _, scenario := range []string{"go live before encoder", "wait for new session", "chapter during ingest"} {
		t.Run(scenario, func(t *testing.T) {
			f := newFixture(t)
			ctx := context.Background()
			put := func(rkey string, createdAt time.Time, endedAt *time.Time) string {
				rec := placestream.Livestream{CreatedAt: createdAt.Format(time.RFC3339)}
				if endedAt != nil {
					ended := endedAt.Format(time.RFC3339)
					rec.EndedAt = &ended
				}
				var buf bytes.Buffer
				require.NoError(t, rec.MarshalCBOR(&buf))
				data := buf.Bytes()
				uri := "at://" + streamer + "/place.stream.livestream/" + rkey
				require.NoError(t, f.m.CreateLivestream(ctx, &model.Livestream{
					URI: uri, CID: rkey, RepoDID: streamer, CreatedAt: createdAt, Livestream: &data,
				}))
				return uri
			}
			var endedAt *time.Time
			if scenario == "wait for new session" {
				end := t0.Add(-time.Minute)
				endedAt = &end
			}
			initial := put("initial", t0.Add(-10*time.Minute), endedAt)
			h := newHarness(t, func(c *Config) { c.Subject = LatestLivestream(f.m) })
			h.w.StartSession(ctx, streamer, t0)
			say(h, autoTrack, "c1", 0, "early")
			h.buffered(streamer, 1)
			h.flushed()
			calls := h.repos.snapshot()
			media := func(c publishCall) string { return c.transcript().Media.TamlTranscript_HostedMedia.Record }
			if scenario == "wait for new session" {
				require.Empty(t, calls, "an ended prior stream must not receive this session's words")
				current := put("current", t0, nil)
				say(h, autoTrack, "c2", 1000, "bird")
				h.buffered(streamer, 2)
				h.w.StopSession(streamer)
				calls = h.repos.snapshot()
				require.Len(t, calls, 2)
				require.Equal(t, "early bird", calls[0].chunk().Text)
				require.Equal(t, current, media(calls[1]))
				return
			}
			require.Len(t, calls, 2)
			require.Equal(t, "early", calls[0].chunk().Text)
			require.Equal(t, initial, media(calls[1]))
			if scenario == "chapter during ingest" {
				chapter := put("chapter", t0.Add(time.Minute), nil)
				say(h, autoTrack, "c2", 60_000, "later", "chapter")
				h.buffered(streamer, 2)
				h.flushed()
				calls = h.repos.snapshot()
				require.Len(t, calls, 4)
				require.Equal(t, "later chapter", calls[2].chunk().Text)
				require.Equal(t, chapter, media(calls[3]))
				require.NotEqual(t, calls[1].uri(), calls[3].uri(), "a new livestream record starts a new transcript")
				require.Nil(t, calls[3].transcript().DerivedFrom, "and is not a version of the old one")
			}
		})
	}
}

func TestWriterBackfillsFromTheHubWithoutDuplicates(t *testing.T) {
	h := newHarness(t, nil)
	say(h, autoTrack, "c1", 0, "before")
	say(h, autoTrack, "c2", 1000, "start")
	h.w.StartSession(context.Background(), streamer, t0)
	// The same cue arriving live after the backfill is not counted twice.
	say(h, autoTrack, "c2", 1000, "start")
	say(h, autoTrack, "c3", 2000, "after")
	h.buffered(streamer, 3)
	h.flushed()
	calls := h.repos.snapshot()
	require.Len(t, calls, 2)
	require.Equal(t, "before start after", calls[0].chunk().Text)
}

func TestWriterGivesUpAtSessionEndWithoutHanging(t *testing.T) {
	h := newHarness(t, nil)
	h.repos.fail = func(int) error { return errors.New("down for good") }
	h.w.StartSession(context.Background(), streamer, t0)
	say(h, autoTrack, "c1", 0, "x")
	h.buffered(streamer, 1)
	h.w.StopSession(streamer)
	require.Len(t, h.repos.snapshot(), 4, "the final flush tries a few times, then stops")
	require.Empty(t, h.repos.written())
}

func TestWriterNeverBlocksTheHub(t *testing.T) {
	tick := make(chan time.Time)
	h := newHarness(t, func(c *Config) { c.Tick = tick })
	h.repos.block = make(chan struct{})
	h.w.StartSession(context.Background(), streamer, t0)
	say(h, autoTrack, "c0", 0, "x")
	h.buffered(streamer, 1)
	go func() { tick <- time.Time{} }() // the session's flush now hangs inside the publisher

	done := make(chan struct{})
	go func() {
		for i := 1; i < 2000; i++ {
			say(h, autoTrack, fmt.Sprintf("c%d", i), int64(i)*1000, "word")
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the hub was held up by a writer that is stuck on the PDS")
	}
	close(h.repos.block)
	// Before the session ends, only the tick's flush, held in the publisher
	// until now, can write a record.
	require.Eventually(t, func() bool { return len(h.repos.written()) > 0 }, 5*time.Second, time.Millisecond, "a tick flushes the session")
}

type fakeIndex struct {
	Index
	mu      sync.Mutex
	indexed []string
}

func (f *fakeIndex) UpsertTamlTranscript(_ context.Context, rec ingdasl.TamlTranscript, uri syntax.ATURI) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.indexed = append(f.indexed, uri.String())
	return errors.New("index trouble is not a write failure")
}

func (f *fakeIndex) UpsertTamlChunk(_ context.Context, rec ingdasl.TamlChunk, uri syntax.ATURI) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.indexed = append(f.indexed, uri.String()+" "+rec.Text)
	return errors.New("index trouble is not a write failure")
}

func TestWriterIndexesWhatItWrites(t *testing.T) {
	index := &fakeIndex{}
	h := newHarness(t, func(c *Config) { c.Index = index })
	h.w.StartSession(context.Background(), streamer, t0)
	say(h, autoTrack, "c1", 0, "hi")
	h.buffered(streamer, 1)
	h.w.StopSession(streamer)
	calls := h.repos.snapshot()
	require.Len(t, calls, 2, "a failing index does not make the write retry")
	index.mu.Lock()
	defer index.mu.Unlock()
	require.Equal(t, []string{calls[0].uri() + " hi", calls[1].uri()}, index.indexed)
}

func TestNewWriterNeedsItsParts(t *testing.T) {
	_, err := NewWriter(Config{})
	require.Error(t, err)
	_, err = NewWriter(Config{Hub: captions.NewHub(0), Publisher: &fakeRepos{}})
	require.Error(t, err, "no subject resolver")
}

func TestRetryAfter(t *testing.T) {
	now := t0
	d, ok := retryAfter(echo.NewHTTPError(http.StatusTooManyRequests, "http 429 from upstream (will reset at 2026-09-30T12:02:00Z)"), now)
	require.True(t, ok)
	require.Equal(t, 2*time.Minute, d)

	d, ok = retryAfter(fmt.Errorf("wrapped: %w", echo.NewHTTPError(http.StatusTooManyRequests, "rate-limited by upstream, but ratelimit header not found")), now)
	require.True(t, ok)
	require.Equal(t, backoffMin, d)

	_, ok = retryAfter(echo.NewHTTPError(http.StatusInternalServerError, "boom"), now)
	require.False(t, ok)
	_, ok = retryAfter(errors.New("boom"), now)
	require.False(t, ok)
}

func TestWriterRestartedStreamGetsAFreshSessionWhileTheOldOneFlushes(t *testing.T) {
	h := newHarness(t, nil)
	h.repos.block = make(chan struct{}) // the old session's last write is stuck
	ctx1, cancel1 := context.WithCancel(context.Background())
	h.w.StartSession(ctx1, streamer, t0)
	say(h, autoTrack, "c1", 0, "before", "restart")
	h.buffered(streamer, 2)
	cancel1() // the stream timed out

	h.w.StartSession(context.Background(), streamer, t0.Add(time.Hour))
	say(h, autoTrack, "c2", 3_600_000, "after", "restart")
	h.buffered(streamer, 2)
	close(h.repos.block)
	h.w.Stop() // waits for both sessions: the restarted one and the old one still flushing

	var texts []string
	for _, c := range only(h.repos.snapshot(), constants.TAML_CHUNK) {
		texts = append(texts, c.chunk().Text)
	}
	require.Contains(t, texts, "before restart", "the old session still wrote its words")
	require.Contains(t, texts, "after restart", "the new session is not swallowed by the old one")
}

func TestWriterReconcilesDroppedFinalEventsAtTeardown(t *testing.T) {
	h := newHarness(t, nil)
	h.w.StartSession(context.Background(), streamer, t0)
	h.w.mu.Lock()
	s := h.w.sessions[streamer]
	h.w.mu.Unlock()
	// Block the collector, not the nonblocking viewer path, to force overflow.
	s.mu.Lock()
	for i := range 1000 {
		h.hub.Publish(streamer, autoTrack, captions.Cue{ID: fmt.Sprint(i), Text: fmt.Sprintf("word%d", i), Start: t0.Add(time.Duration(i) * time.Millisecond), End: t0.Add(time.Duration(i+1) * time.Millisecond), Final: true})
	}
	s.mu.Unlock()
	h.w.StopSession(streamer)
	calls := only(h.repos.snapshot(), constants.TAML_CHUNK)
	total := 0
	for _, call := range calls {
		total += len(decode(call.chunk()))
	}
	require.Equal(t, 1000, total, "archival delivery reconciles the hub after a lossy viewer subscription overflows")
}

func TestWriterShutdownWaitsForReplacedFinishingSession(t *testing.T) {
	h := newHarness(t, nil)
	h.repos.block = make(chan struct{})
	defer close(h.repos.block)
	ctx, cancel := context.WithCancel(context.Background())
	h.w.StartSession(ctx, streamer, t0)
	say(h, autoTrack, "old", 0, "old", "speech")
	h.buffered(streamer, 2)
	h.w.mu.Lock()
	old := h.w.sessions[streamer]
	h.w.mu.Unlock()
	cancel()
	require.Eventually(t, func() bool { return old.pending() == 2 }, time.Second, time.Millisecond)
	h.w.StartSession(context.Background(), streamer, t0.Add(time.Hour))
	done := make(chan struct{})
	go func() { h.w.Stop(); close(done) }()
	select {
	case <-done:
		t.Fatal("shutdown returned while the replaced session's transcript was still blocked")
	case <-time.After(30 * time.Millisecond):
	}
}

func TestWriterBoundsDedupHistoryWithoutRearchivingExpiredReplay(t *testing.T) {
	h := newHarness(t, nil)
	s := &session{w: h.w, ctx: context.Background(), streamer: streamer, mediaStart: t0, origin: true, tracks: map[string]*trackBuf{}}
	var first captions.Event
	for i := range 100 {
		ev := captions.Event{Streamer: streamer, Track: autoTrack, Cue: captions.Cue{ID: fmt.Sprint(i), Text: fmt.Sprintf("word%d", i), Start: t0.Add(time.Duration(i) * time.Minute), End: t0.Add(time.Duration(i)*time.Minute + time.Second), Final: true}}
		if i == 0 {
			first = ev
		}
		s.take(ev)
		s.flush(context.Background(), false)
		h.advance(time.Minute)
	}
	require.LessOrEqual(t, len(s.tracks[autoTrack.ID].seen), 16, "deduplication retains a bounded replay window, not a stream-lifetime ledger")
	s.take(first)
	s.flush(context.Background(), true)
	calls := only(h.repos.snapshot(), constants.TAML_CHUNK)
	latest := map[string]string{}
	for _, c := range calls {
		latest[c.rkey] = c.chunk().Text
	}
	var words []string
	for _, text := range latest {
		words = append(words, strings.Fields(text)...)
	}
	require.Len(t, words, 100, "an expired replay is not written again")
}

func TestWriterExtendedCanonicalIDStaysDeduplicated(t *testing.T) {
	h := newHarness(t, func(cfg *Config) { cfg.Hub = captions.NewHub(time.Second) })
	h.hub = h.w.cfg.Hub
	h.w.StartSession(context.Background(), streamer, t0)
	cue := captions.Cue{ID: "long", Text: "A long line", Start: t0.Add(100 * time.Millisecond), End: t0.Add(300 * time.Millisecond), Final: true}
	h.hub.PublishCanonical(streamer, autoTrack, cue)
	h.buffered(streamer, 3)
	cue.Start = cue.End
	cue.End = t0.Add(2 * time.Second)
	h.hub.PublishCanonical(streamer, autoTrack, cue)
	h.flushed()
	h.flushed()
	h.w.StopSession(streamer)
	calls := only(h.repos.snapshot(), constants.TAML_CHUNK)
	require.Len(t, calls, 1, "extending a canonical cue updates its deduplication lifetime, not just its pending words")
	require.Equal(t, int64(2000), decode(calls[0].chunk())[2].EndMs)
}

func TestPublishClipCutsTheTranscript(t *testing.T) {
	h := newHarness(t, nil)
	say(h, autoTrack, "c1", 0, "before")
	say(h, autoTrack, "c2", 9800, "over", "the", "edge")
	say(h, autoTrack, "c3", 15_000, "inside")
	say(h, autoTrack, "c4", 30_000, "after")
	video := "at://did:plc:clipper/place.stream.video/3clip"
	audio := &comatproto.RepoStrongRef{Uri: "at://" + streamer + "/ing.dasl.muxl.track/3audio", Cid: "bafyaudio"}
	refs := h.w.PublishClip(context.Background(), streamer, video, audio, t0.Add(10*time.Second), 10*time.Second)

	calls := h.repos.snapshot()
	require.Len(t, calls, 2)
	require.Equal(t, []string{calls[1].uri()}, []string{refs[0].Uri})
	require.Equal(t, Target{Repo: streamer}, calls[1].target)
	require.Equal(t, "over the edge inside", calls[0].chunk().Text)
	require.Equal(t, int64(0), calls[0].chunk().StartMs, "offsets count from the start of the clip")
	require.Equal(t, []int64{100, 300, 300, -4300, 300}, calls[0].chunk().Timings)
	media := calls[1].transcript().Media.TamlTranscript_HostedMedia
	require.Equal(t, video, media.Record)
	require.Equal(t, audio, media.Audio)
	require.Nil(t, calls[1].transcript().OriginMs)
}
