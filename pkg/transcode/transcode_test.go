package transcode

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/branding"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/crypto/spkey"
	"stream.place/streamplace/pkg/ingdasl"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/muxl"
	"stream.place/streamplace/pkg/statedb"
	"stream.place/streamplace/pkg/vod"
	"stream.place/streamplace/test"
)

func TestRuntimeBrandingTranscodeLadder(t *testing.T) {
	ctx := context.Background()
	cli := &config.CLI{DBURL: ":memory:", BroadcasterHost: "station.example", ServerHost: "station.example", DataDir: t.TempDir()}
	mod, err := model.MakeDB(":memory:")
	require.NoError(t, err)
	state, err := statedb.MakeDB(ctx, cli, nil, mod)
	require.NoError(t, err)

	// Unset branding key defaults to high-quality AV1 ladder.
	def := ResolveLadder(state, cli.BroadcasterDID(), "")
	require.NotEmpty(t, def)
	require.Equal(t, "av1", def[0].Codec)
	require.Equal(t, 1080, def[0].Height)

	// Invalid ladder JSON is rejected by branding.Normalize.
	_, err = branding.Normalize(BrandingLadderKey, []byte(`[{"name":"bad","codec":"vp6","width":640,"height":360}]`))
	require.Error(t, err)

	// Valid runtime override stored in statedb takes effect immediately.
	customJSON := `[{"name":"720p-av1","codec":"av1","width":1280,"height":720,"bitrate":2200000,"preset":10,"crf":30},{"name":"360p-h264","codec":"h264","width":640,"height":360,"bitrate":700000}]`
	canon, err := branding.Normalize(BrandingLadderKey, []byte(customJSON))
	require.NoError(t, err)
	require.NoError(t, state.PutBrandingBlob(cli.BroadcasterDID(), BrandingLadderKey, branding.TextMime, canon, nil, nil))

	got := ResolveLadder(state, cli.BroadcasterDID(), "720p")
	require.Len(t, got, 2)
	require.Equal(t, "av1", got[0].Codec)
	require.Equal(t, 720, got[0].Height)
	require.Equal(t, "h264", got[1].Codec)
	require.Equal(t, 360, got[1].Height)

	// TargetsForSource never upscales and skips same-codec same-res duplicates.
	h264Targets := TargetsForSource(got, 640, 360, "avc1.640028")
	require.Len(t, h264Targets, 1, "640x360 H.264 source gets 640x360 AV1 rung but skips redundant 360p H.264")
	require.Equal(t, "av1", h264Targets[0].Codec)
	require.Equal(t, 640, h264Targets[0].Width)
	require.Equal(t, 360, h264Targets[0].Height)
}

func TestGStreamerEngineVODAndLive(t *testing.T) {
	ctx := context.Background()
	priv, _, err := spkey.GenerateStreamKey()
	require.NoError(t, err)
	cs, err := spkey.KeyToSigner(priv)
	require.NoError(t, err)
	signer, err := SignerFromCrypto(cs)
	require.NoError(t, err)
	signerDIDKey, err := signer.DIDKey()
	require.NoError(t, err)

	frag, err := test.Files.ReadFile("fixtures/h264-opus-frag.mp4")
	require.NoError(t, err)
	canon, err := muxl.RunMuxlCanonicalize(ctx, frag, nil)
	require.NoError(t, err)

	// Extract first GoP video segment for fast, deterministic transcoding.
	events := make(chan *muxl.MuxlEvent, 16)
	unwrapErr := make(chan error, 1)
	go func() {
		unwrapErr <- muxl.RunMuxlUnwrapEvents(ctx, bytes.NewReader(canon), events)
		close(events)
	}()
	var gopVideo []byte
	for ev := range events {
		if (ev.Type == "segment" || ev.Type == "signed-segment") && len(ev.Tracks["1"]) > 0 && len(gopVideo) == 0 {
			gopVideo = append([]byte(nil), ev.Tracks["1"]...)
		}
	}
	require.NoError(t, <-unwrapErr)
	require.NotEmpty(t, gopVideo)

	engine := NewGStreamerEngine(signer, 2)
	presetFast := 12
	crf := 34
	targets := []Target{
		{ID: 100, Name: "120p-av1", MediaType: "video", Codec: "av1", Width: 160, Height: 120, Preset: &presetFast, CRF: &crf},
		{ID: 101, Name: "120p-h264", MediaType: "video", Codec: "h264", Width: 160, Height: 120, Bitrate: 250_000},
	}

	for _, mode := range []Mode{ModeVOD, ModeLive} {
		t.Run(string(mode), func(t *testing.T) {
			inCh := make(chan Segment, 1)
			inCh <- Segment{TrackID: 1, Seq: 0, Data: gopVideo}
			close(inCh)

			outCh := make(chan Segment, 4)
			errCh := make(chan error, 1)
			go func() {
				defer close(outCh)
				errCh <- engine.Transcode(ctx, JobSpec{
					JobID:     "test-" + string(mode),
					Mode:      mode,
					SourceDID: "did:plc:creator",
					Targets:   targets,
				}, inCh, outCh)
			}()

			gotByTrack := map[uint32][]byte{}
			for seg := range outCh {
				gotByTrack[seg.TrackID] = append(gotByTrack[seg.TrackID], seg.Data...)
			}
			require.NoError(t, <-errCh)
			require.Len(t, gotByTrack, 2)

			// Verify both AV1 and H.264 outputs pass S2PA verification with c2pa.transcoded.
			for _, tid := range []uint32{100, 101} {
				verified, err := media.VerifySegmentC2PA(ctx, gotByTrack[tid])
				require.NoError(t, err)
				require.NotEmpty(t, verified)
				require.Equal(t, tid, verified[0].TrackID)
				require.Equal(t, signerDIDKey, verified[0].SigningKey)
				require.Equal(t, "did:plc:creator", verified[0].Creator)
				require.True(t, media.HasC2PAAction(verified[0].Manifest, "c2pa.transcoded"))
			}

			// Multi-codec renditions at the same size (120p AV1 + 120p H.264) collapse
			// into one WebRTC playback packet with both codecs and one copy of audio.
			if mode == ModeLive {
				mm, err := media.MakeMediaManager(ctx, &config.CLI{BroadcasterHost: "node.test"}, nil, nil, nil, nil, nil)
				require.NoError(t, err)
				addendum := append(append([]byte(nil), gotByTrack[100]...), gotByTrack[101]...)
				named := mm.PacketizeRenditionsNamed(ctx, canon, addendum)
				require.Len(t, named, 1)
				require.Equal(t, "120p", named[0].Name)
				require.Equal(t, []uint32{100, 101}, named[0].TrackIDs)
				require.Len(t, named[0].Packet.Video, 2)
				require.NotEmpty(t, named[0].Packet.Audio)
				mimes := []string{named[0].Packet.Video[0].MimeType, named[0].Packet.Video[1].MimeType}
				require.ElementsMatch(t, []string{"video/AV1", "video/H264"}, mimes)
			}
		})
	}
}

func TestTranscodeVODTrackEndToEnd(t *testing.T) {
	ctx := context.Background()
	cli := &config.CLI{DBURL: ":memory:", BroadcasterHost: "station.example", ServerHost: "station.example", DataDir: t.TempDir()}
	mod, err := model.MakeDB(":memory:")
	require.NoError(t, err)
	state, err := statedb.MakeDB(ctx, cli, nil, mod)
	require.NoError(t, err)
	repo, err := atproto.MakeServerRepo(ctx, cli, state)
	require.NoError(t, err)
	t.Cleanup(func() { _ = repo.Close() })
	store, err := blob.NewFileStore(t.TempDir())
	require.NoError(t, err)

	// Store a real single-track canonical H.264 video blob in store.
	frag, err := test.Files.ReadFile("fixtures/h264-opus-frag.mp4")
	require.NoError(t, err)
	canon, err := muxl.RunMuxlCanonicalize(ctx, frag, nil)
	require.NoError(t, err)
	byTrack, err := media.SplitCanonicalTracks(ctx, canon)
	require.NoError(t, err)
	srcTracks, err := vod.StoreCanonicalTracks(ctx, store, vod.StagingPrefix+"src", bytes.NewReader(byTrack[1]))
	require.NoError(t, err)
	require.Len(t, srcTracks, 1)
	srcCID := srcTracks[0].CID

	signer, err := StationSigner(cli)
	require.NoError(t, err)
	engine := NewGStreamerEngine(signer, 2)
	presetFast := 12
	crf := 34

	produced, err := TranscodeVODTrack(ctx, cli, state, store, engine, VODTranscodeInput{
		SourceCID: srcCID,
		SourceURI: "at://did:plc:creator/ing.dasl.muxl.track/src1",
		SourceDID: "did:plc:creator",
		Targets: []Target{
			{ID: 100, Name: "120p-av1", MediaType: "video", Codec: "av1", Width: 160, Height: 120, Preset: &presetFast, CRF: &crf},
		},
	})
	require.NoError(t, err)
	require.Len(t, produced, 1)
	require.Contains(t, produced[0].Codec, "av01")

	// Station server repo committed and indexed the derived track under sourceCID.
	derived, err := mod.GetDerivedTracks(ctx, []string{srcCID}, nil, "")
	require.NoError(t, err)
	require.Len(t, derived, 1)
	require.Equal(t, cli.ServerDID(), derived[0].RepoDID)
	rec, err := derived[0].ToRecord()
	require.NoError(t, err)
	mt := rec.(*ingdasl.MuxlTrack)
	require.NotEmpty(t, mt.Signers)
	require.Len(t, mt.DerivedFrom, 1)
	require.Equal(t, srcCID, mt.DerivedFrom[0].MuxlTrack_TrackSource.Cid)

	// Origin record is also indexed for the derived rendition blob.
	origins, err := mod.GetMediaOriginsByBlob(ctx, produced[0].CID)
	require.NoError(t, err)
	require.Len(t, origins, 1)
	require.Equal(t, cli.ServerDID(), origins[0].ServerDID)
}

type failingEngine struct{ err error }

func (f failingEngine) Transcode(_ context.Context, _ JobSpec, _ <-chan Segment, _ chan<- Segment) error {
	return f.err
}

func TestTranscodeVODTrackEarlyEngineErrorDoesNotDeadlock(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	store, err := blob.NewFileStore(t.TempDir())
	require.NoError(t, err)

	// Build a multi-GoP canonical source blob with more segments than inCh buffer (4).
	frag, err := test.Files.ReadFile("fixtures/h264-opus-frag.mp4")
	require.NoError(t, err)
	canon, err := muxl.RunMuxlCanonicalize(ctx, frag, nil)
	require.NoError(t, err)
	byTrack, err := media.SplitCanonicalTracks(ctx, canon)
	require.NoError(t, err)
	var multi bytes.Buffer
	for range 8 {
		multi.Write(byTrack[1])
	}
	srcTracks, err := vod.StoreCanonicalTracks(ctx, store, vod.StagingPrefix+"multi", bytes.NewReader(multi.Bytes()))
	require.NoError(t, err)
	require.Len(t, srcTracks, 1)

	wantErr := errors.New("boom: encoder crashed on first frame")
	_, err = TranscodeVODTrack(ctx, nil, nil, store, failingEngine{err: wantErr}, VODTranscodeInput{
		SourceCID: srcTracks[0].CID,
		SourceDID: "did:plc:creator",
		Targets:   []Target{{ID: 100, Name: "120p-av1", MediaType: "video", Codec: "av1", Width: 160, Height: 120}},
	})
	require.ErrorIs(t, err, wantErr)
}

func TestLivepeerEngineDefaultsAndGuards(t *testing.T) {
	ctx := context.Background()
	priv, _, err := spkey.GenerateStreamKey()
	require.NoError(t, err)
	cs, err := spkey.KeyToSigner(priv)
	require.NoError(t, err)
	signer, err := SignerFromCrypto(cs)
	require.NoError(t, err)

	lp := NewLivepeerEngine(&config.CLI{LivepeerGatewayURL: "http://127.0.0.1:9"}, signer)

	// ResolveLadderForEngine defaults to H.264 for Livepeer, AV1 for GStreamer.
	lpLadder := ResolveLadderForEngine(nil, "", "", lp)
	require.NotEmpty(t, lpLadder)
	for _, rung := range lpLadder {
		require.Equal(t, "h264", rung.Codec)
	}
	gstLadder := ResolveLadderForEngine(nil, "", "", NewGStreamerEngine(signer, 1))
	require.NotEmpty(t, gstLadder)
	require.Equal(t, "av1", gstLadder[0].Codec)

	// Livepeer explicitly rejects ModeVOD (single-track audio-less blobs).
	inCh := make(chan Segment)
	close(inCh)
	outCh := make(chan Segment, 1)
	err = lp.Transcode(ctx, JobSpec{
		Mode:      ModeVOD,
		SourceDID: "did:plc:creator",
		Targets:   []Target{{ID: 100, Name: "360p-h264", MediaType: "video", Codec: "h264", Width: 640, Height: 360}},
	}, inCh, outCh)
	require.Error(t, err)
	require.ErrorContains(t, err, "VOD")

	// Livepeer explicitly rejects non-empty target lists with no H.264 targets.
	inCh2 := make(chan Segment)
	close(inCh2)
	err = lp.Transcode(ctx, JobSpec{
		Mode:      ModeLive,
		SourceDID: "did:plc:creator",
		Targets:   []Target{{ID: 100, Name: "360p-av1", MediaType: "video", Codec: "av1", Width: 640, Height: 360}},
	}, inCh2, outCh)
	require.Error(t, err)
	require.ErrorContains(t, err, "only supports h264")

	// sourceVideoInfo extracts positive nanosecond duration for Livepeer spseg.Duration.
	frag, err := test.Files.ReadFile("fixtures/h264-opus-frag.mp4")
	require.NoError(t, err)
	canon, err := muxl.RunMuxlCanonicalize(ctx, frag, nil)
	require.NoError(t, err)
	info, err := sourceVideoInfo(ctx, canon)
	require.NoError(t, err)
	require.Greater(t, info.DurationNS, int64(0))
}
