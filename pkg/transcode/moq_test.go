package transcode

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/crypto/spkey"
	"stream.place/streamplace/pkg/ingdasl"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/model"
	spmoq "stream.place/streamplace/pkg/moq"
	"stream.place/streamplace/pkg/muxl"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/statedb"
	"stream.place/streamplace/pkg/vod"
	"stream.place/streamplace/test"
)

func TestServiceAuthJWT(t *testing.T) {
	ctx := context.Background()
	priv, err := atcrypto.GeneratePrivateKeyK256()
	require.NoError(t, err)
	pub, err := priv.PublicKey()
	require.NoError(t, err)
	otherPriv, err := atcrypto.GeneratePrivateKeyK256()
	require.NoError(t, err)

	callerDID := "did:web:caller.example"
	transcoderDID := "did:web:transcoder.example"
	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{
		DID: syntax.DID(callerDID),
		Keys: map[string]identity.VerificationMethod{
			"atproto": {Type: "Multikey", PublicKeyMultibase: pub.Multibase()},
		},
	})

	tok, err := SignServiceAuth(priv, callerDID, transcoderDID, time.Minute)
	require.NoError(t, err)

	// Valid token + allowlisted caller succeeds.
	got, err := VerifyServiceAuth(ctx, tok, []string{transcoderDID}, []string{callerDID}, false, dir)
	require.NoError(t, err)
	require.Equal(t, callerDID, got)

	// Disallowed caller is rejected.
	_, err = VerifyServiceAuth(ctx, tok, []string{transcoderDID}, []string{"did:web:other.example"}, false, dir)
	require.ErrorContains(t, err, "not in allowed")

	// Wrong audience is rejected.
	_, err = VerifyServiceAuth(ctx, tok, []string{"did:web:wrong.example"}, []string{callerDID}, false, dir)
	require.Error(t, err)

	// Wrong signing key is rejected.
	badSig, err := SignServiceAuth(otherPriv, callerDID, transcoderDID, time.Minute)
	require.NoError(t, err)
	_, err = VerifyServiceAuth(ctx, badSig, []string{transcoderDID}, []string{callerDID}, false, dir)
	require.Error(t, err)

	// Missing token rejected unless wide-open with empty allowlist.
	_, err = VerifyServiceAuth(ctx, "", []string{transcoderDID}, nil, false, dir)
	require.Error(t, err)
	got, err = VerifyServiceAuth(ctx, "", []string{transcoderDID}, nil, true, dir)
	require.NoError(t, err)
	require.Equal(t, "wide-open", got)
}

func TestMoQTranscodeVODAndLive(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// Caller identity (station submitting jobs) and transcoder identity.
	callerPriv, err := atcrypto.GeneratePrivateKeyK256()
	require.NoError(t, err)
	callerPub, err := callerPriv.PublicKey()
	require.NoError(t, err)
	callerDID := "did:web:station.example"
	transcoderDID := "did:web:worker.example"

	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{
		DID: syntax.DID(callerDID),
		Keys: map[string]identity.VerificationMethod{
			"atproto": {Type: "Multikey", PublicKeyMultibase: callerPub.Multibase()},
		},
	})

	// Transcoder signing key for S2PA c2pa.transcoded outputs.
	workerPriv, _, err := spkey.GenerateStreamKey()
	require.NoError(t, err)
	workerCS, err := spkey.KeyToSigner(workerPriv)
	require.NoError(t, err)
	workerSigner, err := SignerFromCrypto(workerCS)
	require.NoError(t, err)
	workerDIDKey, err := workerSigner.DIDKey()
	require.NoError(t, err)

	// Allocate a free UDP port for the loopback MoQ transcoder listener.
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	require.NoError(t, err)
	moqAddr := pc.LocalAddr().String()
	require.NoError(t, pc.Close())

	selfCert, err := spmoq.NewSelfSignedCert()
	require.NoError(t, err)
	tlsFiles, err := spmoq.ManagedTLSFiles(t.TempDir(), selfCert.Certificate)
	require.NoError(t, err)

	workerCLI := &config.CLI{
		ServerHost:              "worker.example",
		BroadcasterHost:         "worker.example",
		MoqAddr:                 moqAddr,
		TranscodeAllowedCallers: []string{callerDID},
	}
	moqURL := "moqt://" + moqAddr + "?" + spmoq.CertHashParam + "=" + selfCert.Hash()

	// Discovery HTTP server mimicking --role=transcoder's getBroadcaster endpoint.
	discovery := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/xrpc/place.stream.broadcast.getBroadcaster" {
			http.NotFound(w, r)
			return
		}
		srv := transcoderDID
		_ = json.NewEncoder(w).Encode(placestream.BroadcastGetBroadcaster_Output{
			Broadcaster: transcoderDID,
			Server:      &srv,
			MoqURL:      &moqURL,
		})
	}))
	defer discovery.Close()

	// Start the dedicated MoQ transcoder server.
	moqSrv := NewMoQServer(workerCLI, NewGStreamerEngine(workerSigner, 2), dir)
	srvCtx, stopSrv := context.WithCancel(ctx)
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		_ = moqSrv.ListenAndServe(srvCtx, moqAddr, tlsFiles)
	}()
	defer func() {
		stopSrv()
		<-srvDone
	}()
	// Give the UDP listener a moment to bind.
	time.Sleep(150 * time.Millisecond)

	// Extract two canonical video GoPs from fixture.
	frag, err := test.Files.ReadFile("fixtures/h264-opus-frag.mp4")
	require.NoError(t, err)
	canon, err := muxl.RunMuxlCanonicalize(ctx, frag, nil)
	require.NoError(t, err)
	events := make(chan *muxl.MuxlEvent, 16)
	unwrapErr := make(chan error, 1)
	go func() {
		unwrapErr <- muxl.RunMuxlUnwrapEvents(ctx, bytes.NewReader(canon), events)
		close(events)
	}()
	var gops [][]byte
	for ev := range events {
		if (ev.Type == "segment" || ev.Type == "signed-segment") && len(ev.Tracks["1"]) > 0 {
			gops = append(gops, append([]byte(nil), ev.Tracks["1"]...))
		}
	}
	require.NoError(t, <-unwrapErr)
	require.NotEmpty(t, gops)

	presetFast := 12
	crf := 34
	targets := []Target{
		{ID: 100, Name: "120p-av1", MediaType: "video", Codec: "av1", Width: 160, Height: 120, Preset: &presetFast, CRF: &crf},
		{ID: 101, Name: "120p-h264", MediaType: "video", Codec: "h264", Width: 160, Height: 120, Bitrate: 250_000},
	}

	callerCLI := &config.CLI{ServerHost: "station.example", BroadcasterHost: "station.example"}
	clientEngine := NewMoQEngine(callerCLI, []string{discovery.URL}, callerPriv)
	clientEngine.HTTPClient = discovery.Client()

	// 1. Authorized caller succeeds in both ModeVOD and ModeLive over MoQ.
	for _, mode := range []Mode{ModeVOD, ModeLive} {
		t.Run(string(mode), func(t *testing.T) {
			inCh := make(chan Segment, len(gops))
			for i, g := range gops {
				inCh <- Segment{TrackID: 1, Seq: uint64(i), Data: g}
			}
			close(inCh)

			outCh := make(chan Segment, len(gops)*len(targets))
			errCh := make(chan error, 1)
			go func() {
				defer close(outCh)
				errCh <- clientEngine.Transcode(ctx, JobSpec{
					Mode:      mode,
					SourceDID: "did:plc:creator",
					Targets:   targets,
				}, inCh, outCh)
			}()

			gotByTrack := map[uint32][][]byte{}
			for seg := range outCh {
				gotByTrack[seg.TrackID] = append(gotByTrack[seg.TrackID], seg.Data)
			}
			require.NoError(t, <-errCh)
			require.Len(t, gotByTrack, 2)
			for _, tid := range []uint32{100, 101} {
				require.NotEmpty(t, gotByTrack[tid])
				if mode == ModeVOD {
					require.Len(t, gotByTrack[tid], len(gops), "VOD mode must return every GoP losslessly")
				}
				verified, err := media.VerifySegmentC2PA(ctx, gotByTrack[tid][0])
				require.NoError(t, err)
				require.Equal(t, tid, verified[0].TrackID)
				require.Equal(t, workerDIDKey, verified[0].SigningKey)
				require.Equal(t, "did:plc:creator", verified[0].Creator)
				require.True(t, media.HasC2PAAction(verified[0].Manifest, "c2pa.transcoded"))
			}
		})
	}

	// 2. Unauthenticated / disallowed caller is rejected by the transcoder.
	unauthEngine := NewMoQEngine(&config.CLI{ServerHost: "evil.example", BroadcasterHost: "evil.example"}, []string{discovery.URL}, nil)
	unauthEngine.HTTPClient = discovery.Client()
	inCh := make(chan Segment, 1)
	inCh <- Segment{TrackID: 1, Seq: 0, Data: gops[0]}
	close(inCh)
	outCh := make(chan Segment, 2)
	err = unauthEngine.Transcode(ctx, JobSpec{Mode: ModeVOD, SourceDID: "did:plc:creator", Targets: targets[:1]}, inCh, outCh)
	require.Error(t, err)
	require.ErrorContains(t, err, "missing service-auth JWT")
}

func TestAutonomousTranscodeFromOrigin(t *testing.T) {
	ctx := context.Background()
	cli := &config.CLI{DBURL: ":memory:", BroadcasterHost: "auto.example", ServerHost: "auto.example", DataDir: t.TempDir()}
	mod, err := model.MakeDB(":memory:")
	require.NoError(t, err)
	state, err := statedb.MakeDB(ctx, cli, nil, mod)
	require.NoError(t, err)
	repo, err := atproto.MakeServerRepo(ctx, cli, state)
	require.NoError(t, err)
	t.Cleanup(func() { _ = repo.Close() })

	// Source node holds the canonical source video blob and serves getVideoBlob.
	srcStore, err := blob.NewFileStore(t.TempDir())
	require.NoError(t, err)
	frag, err := test.Files.ReadFile("fixtures/h264-opus-frag.mp4")
	require.NoError(t, err)
	canon, err := muxl.RunMuxlCanonicalize(ctx, frag, nil)
	require.NoError(t, err)
	byTrack, err := media.SplitCanonicalTracks(ctx, canon)
	require.NoError(t, err)
	srcTracks, err := vod.StoreCanonicalTracks(ctx, srcStore, vod.StagingPrefix+"src", bytes.NewReader(byTrack[1]))
	require.NoError(t, err)
	srcCID := srcTracks[0].CID

	originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/xrpc/place.stream.playback.getVideoBlob" || r.URL.Query().Get("cid") != srcCID {
			http.NotFound(w, r)
			return
		}
		br, err := srcStore.Open(r.Context(), vod.BlobsPrefix+srcCID+".mp4")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer br.Close()
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, srcCID+".mp4", time.Time{}, io.NewSectionReader(br, 0, br.Size()))
	}))
	defer originSrv.Close()

	// Index remote origin for srcCID in the autonomous transcoder's model.
	originURI, err := syntax.ParseATURI("at://did:web:origin.example/" + constants.PLACE_STREAM_MEDIA_ORIGIN + "/" + srcCID)
	require.NoError(t, err)
	require.NoError(t, mod.UpsertMediaOrigin(ctx, placestream.MediaOrigin{
		LexiconTypeID: constants.PLACE_STREAM_MEDIA_ORIGIN,
		Blob:          srcCID,
		Size:          srcTracks[0].Size,
		MimeType:      "video/mp4",
	}, originURI))

	// Autonomous transcoder has an empty store of its own.
	autoStore, err := blob.NewFileStore(t.TempDir())
	require.NoError(t, err)
	signer, err := StationSigner(cli)
	require.NoError(t, err)
	presetFast := 12
	crf := 34

	produced, err := AutonomousTranscodeBlob(
		ctx, cli, mod, state, autoStore, NewGStreamerEngine(signer, 2),
		originSrv.Client(),
		func(context.Context, string) (string, error) { return originSrv.URL, nil },
		VODTranscodeInput{
			SourceCID: srcCID,
			SourceURI: "at://did:plc:creator/ing.dasl.muxl.track/src1",
			SourceDID: "did:plc:creator",
			Targets: []Target{
				{ID: 100, Name: "120p-av1", MediaType: "video", Codec: "av1", Width: 160, Height: 120, Preset: &presetFast, CRF: &crf},
			},
		},
	)
	require.NoError(t, err)
	require.Len(t, produced, 1)

	// Derived track is indexed and committed in the autonomous transcoder's own repo!
	derived, err := mod.GetDerivedTracks(ctx, []string{srcCID}, nil, "")
	require.NoError(t, err)
	require.Len(t, derived, 1)
	require.Equal(t, cli.ServerDID(), derived[0].RepoDID)
	rec, err := derived[0].ToRecord()
	require.NoError(t, err)
	mt := rec.(*ingdasl.MuxlTrack)
	require.Equal(t, srcCID, mt.DerivedFrom[0].MuxlTrack_TrackSource.Cid)
	require.NotEmpty(t, mt.Signers)
}
