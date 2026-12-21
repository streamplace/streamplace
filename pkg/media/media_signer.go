package media

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/decred/dcrd/dcrec/secp256k1"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"stream.place/streamplace/pkg/aqtime"
	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/crypto/aqpub"
	"stream.place/streamplace/pkg/crypto/signers"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/muxl"
	"stream.place/streamplace/pkg/stt"
)

var signerTracer = otel.Tracer("signer")

type MediaSigner interface {
	// SignSegmentStream streams an fMP4 input through muxl-sign's per-segment
	// signer, emitting one signed-segment event per GoP on eventCh. The
	// segment bytes routed in each event are bare canonical .m4s
	// ([c2pa-uuid][muxl-uuid][moof][mdat] per track) — no flat wrapper.
	// sourceTrackMeta carries the input's audio alternate groups and track
	// names into the signed catalogs (the OBS plugin's stems); other inputs
	// leave it off, since muxers disagree on what those fields mean.
	SignSegmentStream(ctx context.Context, input io.Reader, eventCh chan *muxl.MuxlEvent, sourceTrackMeta bool) error
	Pub() aqpub.Pub
	Streamer() string
	DID() string
}

var DoReplay = false

// Manifester builds the C2PA manifest JSON SignSegmentStream embeds in each
// signed GoP. Production uses *ManifestBuilder (model-driven); tests can plug
// in a stub to drive mid-stream manifest changes.
type Manifester interface {
	BuildManifest(ctx context.Context, streamerName string, start int64) ([]byte, error)
}

type MediaSignerLocal struct {
	StreamerName     string
	Signer           crypto.Signer
	AQPub            aqpub.Pub
	Cert             []byte
	TAURL            string
	did              string
	manifestBuilder  Manifester
	PrebuiltManifest []byte // Optional: use this manifest instead of building one
	sigs             [][]byte
	cli              *config.CLI
}

func prepareCert(ctx context.Context, cli *config.CLI, signer crypto.Signer) ([]byte, error) {

	cert, err := signers.GenerateES256KCert(signer)
	if err != nil {
		return nil, err
	}

	return cert, nil
}

func MakeMediaSigner(ctx context.Context, cli *config.CLI, streamer string, signer crypto.Signer, model model.Model) (MediaSigner, error) {
	cert, err := prepareCert(ctx, cli, signer)
	if err != nil {
		return nil, err
	}
	pub, err := aqpub.FromPublicKey(signer.Public().(*ecdsa.PublicKey))
	if err != nil {
		return nil, err
	}
	did, err := atproto.ParsePubKey(signer.Public().(*ecdsa.PublicKey))
	if err != nil {
		return nil, err
	}
	return &MediaSignerLocal{
		Signer:          signer,
		Cert:            cert,
		StreamerName:    streamer,
		TAURL:           cli.TAURL,
		AQPub:           pub,
		did:             did.DIDKey(),
		manifestBuilder: NewManifestBuilder(model, cli),
		cli:             cli,
	}, nil
}

// NewEphemeralMediaSigner builds a signer around a freshly generated
// secp256k1 key with a self-signed cert and a fixed prebuilt manifest: a
// signer no account stands behind, for tests and the --duplicate-mist-test
// shadow ingest, whose segments must verify but never publish.
func NewEphemeralMediaSigner(streamer string) (*MediaSignerLocal, error) {
	atPriv, err := atcrypto.GeneratePrivateKeyK256()
	if err != nil {
		return nil, err
	}
	secpPriv, _ := secp256k1.PrivKeyFromBytes(atPriv.Bytes())
	if secpPriv == nil {
		return nil, fmt.Errorf("generated key is not a valid secp256k1 key")
	}
	var signer crypto.Signer = secpPriv.ToECDSA()
	cert, err := signers.GenerateES256KCert(signer)
	if err != nil {
		return nil, err
	}
	pub, err := aqpub.FromPublicKey(signer.Public().(*ecdsa.PublicKey))
	if err != nil {
		return nil, err
	}
	did, err := atproto.ParsePubKey(signer.Public().(*ecdsa.PublicKey))
	if err != nil {
		return nil, err
	}
	return &MediaSignerLocal{
		StreamerName: streamer,
		Signer:       signer,
		AQPub:        pub,
		Cert:         cert,
		did:          did.DIDKey(),
		PrebuiltManifest: []byte(`{
			"title": "Unpublished RTMP shadow",
			"assertions": [
				{"label":"c2pa.actions","data":{"actions":[{"action":"c2pa.created"}]}},
				{"label":"cawg.metadata","data":{
					"@context":{"dc":"http://purl.org/dc/elements/1.1/"},
					"dc:creator":"did:example:rtmp-shadow","dc:title":"Unpublished RTMP shadow",
					"dc:date":"1970-01-01T00:00:00.000Z"
				}}
			]
		}`),
	}, nil
}

func (ms *MediaSignerLocal) Streamer() string {
	return ms.StreamerName
}

// buildManifest produces the C2PA manifest JSON for this signer: a prebuilt
// manifest if set, else the model-driven ManifestBuilder, else a minimal
// fallback. `start` seeds the cawg.metadata/dc:date — for the streaming
// signer that's a stream-level placeholder the wasm overwrites per segment.
func (ms *MediaSignerLocal) buildManifest(ctx context.Context, start int64) ([]byte, error) {
	switch {
	case len(ms.PrebuiltManifest) > 0:
		return ms.PrebuiltManifest, nil
	case ms.manifestBuilder != nil:
		return ms.manifestBuilder.BuildManifest(ctx, ms.StreamerName, start)
	default:
		log.Warn(ctx, "manifestBuilder is nil, using fallback manifest - this indicates model was not passed to MakeMediaSigner", "streamer", ms.StreamerName)
		title := "livestream"
		ts := aqtime.FromMillis(start).String()
		mani := obj{
			"title": fmt.Sprintf("Livestream Segment at %s", ts),
			"assertions": []obj{
				{
					"label": "c2pa.actions",
					"data": obj{
						"actions": []obj{
							{"action": "c2pa.created", "when": ts},
							{"action": "c2pa.published", "when": ts},
						},
					},
				},
				{
					"label": "cawg.metadata",
					"data": obj{
						"@context":   obj{"dc": "http://purl.org/dc/elements/1.1/"},
						"dc:creator": ms.StreamerName,
						"dc:title":   title,
						"dc:date":    ts,
					},
				},
			},
		}
		return json.Marshal(mani)
	}
}

// SignSegmentStream streams an fMP4 input through muxl-sign's per-segment
// signer, emitting one signed-segment event per GoP on eventCh.
//
// The manifest is fetched FRESH from buildManifest once per GoP via muxl's
// host_get_manifest callback, so connection-lifetime fields (livestream
// EndedAt → c2pa.published, title, metadata config) update mid-stream without
// needing to terminate the RTMP session. Before this, the manifest was sealed
// at connection start and a pre-live → live transition stayed invisible until
// the streamer reconnected.
//
// muxl-sign stamps each segment's arrival-anchored media time into
// cawg.metadata/dc:date, regardless of caption policy or signing delay.
// Signing backend: an *ecdsa.PrivateKey is marshaled to PEM and
// signed in-wasm, otherwise the host-callback path keeps the key out of the
// sandbox.
func (ms *MediaSignerLocal) SignSegmentStream(ctx context.Context, input io.Reader, eventCh chan *muxl.MuxlEvent, sourceTrackMeta bool) error {
	ctx, span := signerTracer.Start(ctx, "SignSegmentStream", trace.WithAttributes(
		attribute.String("streamer", ms.StreamerName),
	))
	defer span.End()
	mm, _ := ctx.Value(captionManagerKey{}).(*MediaManager)
	cli := ms.cli
	if mm != nil {
		cli = mm.cli
	}
	if cli == nil {
		cli = &config.CLI{}
	}
	var engine stt.Engine
	if mm != nil {
		engine = mm.STT
	}
	master := newCaptionMaster(ctx, ms.StreamerName, cli, engine)
	if mm != nil {
		defer mm.registerCaptionMaster(ms.StreamerName, master)()
	}

	// One callback shared by both kinds — track and wrapper manifests are the
	// same JSON in Streamplace today, so a single buildManifest call per GoP
	// covers both. If they ever diverge we split this in two.
	fetchManifest := func() ([]byte, error) {
		data, err := ms.buildManifest(ctx, time.Now().UnixMilli())
		if err == nil {
			master.setManifest(data)
		}
		return data, err
	}
	in := muxl.SignerInput{
		CertPEM:           ms.Cert,
		TrackManifestFn:   fetchManifest,
		WrapperManifestFn: fetchManifest,
		TextFn:            master.text,
		SegmentTimeFn:     master.segmentTime,
		SourceTrackMeta:   sourceTrackMeta,
	}
	var err error
	if in.KeyPEM, in.Sign, err = ms.muxlKey(); err != nil {
		return err
	}
	if in.KeyPEM != nil {
		span.SetAttributes(attribute.String("backend", "pem"))
	} else {
		span.SetAttributes(attribute.String("backend", "host-callback"))
	}
	// A session whose segments are recorded masters a second, archival
	// layout of its captions; see captionArchive.
	if archive := captionArchiveFrom(ctx); archive != nil {
		defer archive.finish()
		master.archiveTo(muxl.SignerInput{CertPEM: in.CertPEM, KeyPEM: in.KeyPEM, Sign: in.Sign}, archive.put)
		defer master.awaitArchive()
	}
	input, finish := master.tee(input)
	defer finish()

	return muxl.RunMuxlSignSegment(ctx, input, in, nil, nil, eventCh)
}

// muxlKey returns ms's key as muxl takes it: PEM for software keys, else a host
// callback that keeps the key out of the sandbox.
func (ms *MediaSignerLocal) muxlKey() (keyPEM []byte, sign func([]byte) ([]byte, error), err error) {
	if _, ok := ms.Signer.(*ecdsa.PrivateKey); ok {
		keyPEM, err := signers.MarshalES256KPrivateKeyPEM(ms.Signer)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to marshal signing key: %w", err)
		}
		return keyPEM, nil, nil
	}
	return nil, muxl.SignerToCallback(ms.Signer, 32), nil
}

// trackSigner signs tracks this node adds to ms's segments, as the streamer.
func (ms *MediaSignerLocal) trackSigner() (trackSigner, error) {
	keyPEM, sign, err := ms.muxlKey()
	if err != nil {
		return trackSigner{}, err
	}
	return trackSigner{creator: ms.Streamer(), cert: ms.Cert, keyPEM: keyPEM, sign: sign}, nil
}

// don't call externally! this is used as a callback for the rust library

func (ms *MediaSignerLocal) Pub() aqpub.Pub {
	return ms.AQPub
}

func (ms *MediaSignerLocal) DID() string {
	return ms.did
}

type RustCallbackSigner struct {
	Signer crypto.Signer
}

func (rcs *RustCallbackSigner) Sign(data []byte) ([]byte, error) {
	digest := sha256.Sum256(data)
	sig, err := rcs.Signer.Sign(rand.Reader, digest[:], nil)
	if err != nil {
		return nil, fmt.Errorf("failed to sign data: %w", err)
	}
	return sig, nil
}
