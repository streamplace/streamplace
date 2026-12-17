package vod

import (
	"encoding/json"
	"fmt"
	"time"

	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/crypto/signers"
	"stream.place/streamplace/pkg/crypto/spkey"
	"stream.place/streamplace/pkg/muxl"
	"stream.place/streamplace/pkg/placestream"
)

// uploadSigner is the per-upload ephemeral signing material. The private
// key exists only for the lifetime of one ProcessVOD call: it signs
// every segment of the upload, then the caller drops it — so once
// processing finishes nobody can mint more signatures under DIDKey.
type uploadSigner struct {
	// SignerInput carries the cert + PKCS#8 key PEM + manifest handed to
	// muxl-sign's sign-segment subcommand.
	SignerInput muxl.SignerInput
	// DIDKey is the did:key derived from the public half. It's recorded
	// on every place.stream.media.track for this upload so verifiers can
	// match the embedded C2PA signatures back to a key.
	DIDKey string
}

// newUploadSigner generates a fresh secp256k1 keypair, self-signs an
// ES256K cert for it, and bundles everything sign-segment needs. The
// private key material lives only in the returned SignerInput; it's
// never persisted.
func newUploadSigner(processedAt time.Time) (*uploadSigner, error) {
	return newUploadSignerWithMetadata(processedAt, "", nil)
}

func newUploadSignerWithMetadata(processedAt time.Time, repoDID string, metadata *placestream.MetadataConfiguration) (*uploadSigner, error) {
	priv, pub, err := spkey.GenerateStreamKey()
	if err != nil {
		return nil, fmt.Errorf("generate signing key: %w", err)
	}
	signer, err := spkey.KeyToSigner(priv)
	if err != nil {
		return nil, fmt.Errorf("convert signing key: %w", err)
	}
	cert, err := signers.GenerateES256KCert(signer)
	if err != nil {
		return nil, fmt.Errorf("generate signing cert: %w", err)
	}
	keyPEM, err := signers.MarshalES256KPrivateKeyPEM(signer)
	if err != nil {
		return nil, fmt.Errorf("marshal signing key: %w", err)
	}
	manifest, err := buildSignManifest(processedAt, repoDID, metadata)
	if err != nil {
		return nil, err
	}
	return &uploadSigner{
		SignerInput: muxl.SignerInput{
			CertPEM:         cert,
			KeyPEM:          keyPEM,
			TrackManifest:   manifest,
			WrapperManifest: manifest,
			Alg:             "es256k",
		},
		DIDKey: pub.DIDKey(),
	}, nil
}

// buildSignManifest produces the C2PA manifest embedded in every signed VOD segment,
// including the uploader's metadata configuration and explicit distribution defaults.
func buildSignManifest(processedAt time.Time, repoDID string, metadata *placestream.MetadataConfiguration) ([]byte, error) {
	ts := processedAt.UTC().Format(time.RFC3339)
	assertions := []map[string]any{
		{
			"label": "c2pa.actions",
			"data": map[string]any{
				"actions": []map[string]any{
					{"action": "c2pa.created", "when": ts},
					{"action": "c2pa.published", "when": ts},
				},
			},
		},
	}
	if repoDID != "" {
		assertions = append(assertions, map[string]any{
			"label": "cawg.metadata",
			"data": map[string]any{
				"@context": map[string]any{
					"dc":          "http://purl.org/dc/elements/1.1/",
					"Iptc4xmpExt": "http://iptc.org/std/Iptc4xmpExt/2008-02-29/",
					"photoshop":   "http://ns.adobe.com/photoshop/1.0/",
					"xmpRights":   "http://ns.adobe.com/xap/1.0/rights/",
				},
				"dc:creator": repoDID,
				"dc:title":   "vod",
				"dc:date":    ts,
			},
		})
	}

	var cfg placestream.MetadataConfiguration
	if metadata != nil {
		cfg = *metadata
	}
	var dp placestream.MetadataDistributionPolicy
	if cfg.DistributionPolicy != nil {
		dp = *cfg.DistributionPolicy
	}
	if dp.AllowGenAiTraining == nil {
		notAllowed := constants.DefaultAllowGenAITraining
		dp.AllowGenAiTraining = &notAllowed
	}
	if dp.ClippingPolicy == nil {
		defaultClip := constants.DefaultClippingPolicy
		dp.ClippingPolicy = &defaultClip
	}
	cfg.DistributionPolicy = &dp

	cfgBytes, err := json.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("marshal metadata configuration: %w", err)
	}
	var cfgObj map[string]any
	if err := json.Unmarshal(cfgBytes, &cfgObj); err != nil {
		return nil, fmt.Errorf("unmarshal metadata configuration: %w", err)
	}
	trainingUse := "notAllowed"
	if *dp.AllowGenAiTraining {
		trainingUse = "allowed"
	}
	assertions = append(assertions,
		map[string]any{
			"label": "place.stream.metadata.configuration",
			"data":  cfgObj,
		},
		map[string]any{
			"label": "cawg.training-mining",
			"data": map[string]any{
				"entries": map[string]any{
					"cawg.ai_generative_training": map[string]any{"use": trainingUse},
				},
			},
		},
	)

	mani := map[string]any{
		"title":      fmt.Sprintf("Streamplace VOD processed at %s", ts),
		"assertions": assertions,
	}
	body, err := json.Marshal(mani)
	if err != nil {
		return nil, fmt.Errorf("marshal sign manifest: %w", err)
	}
	return body, nil
}
