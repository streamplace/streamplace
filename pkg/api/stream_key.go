package api

import (
	"context"
	"crypto"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/decred/dcrd/dcrec/secp256k1"
	"github.com/mr-tron/base58"
	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/media"
)

const desktopPlaceholderKey = "streamplace-desktop"

func (a *StreamplaceAPI) resolveIngestKey(ctx context.Context, key string) (string, error) {
	if key == desktopPlaceholderKey && a.CLI.UpstreamStation != "" {
		return a.StatefulDB.DesktopIngestKey(ctx)
	}
	return key, nil
}

func (a *StreamplaceAPI) MakeMediaSigner(ctx context.Context, keyStr string) (media.MediaSigner, error) {
	return a.makeMediaSigner(ctx, keyStr, false)
}

// makeMediaSigner authenticates a stream key. With pdsProof (the internal
// listener), an upstream node takes an account with no local login on its
// PDS's word, and indexes it until ctx ends.
func (a *StreamplaceAPI) makeMediaSigner(ctx context.Context, keyStr string, pdsProof bool) (media.MediaSigner, error) {
	if len(keyStr) < 2 || keyStr[0] != 'z' {
		return nil, fmt.Errorf("invalid authorization key (not a multibase base58btc string)")
	}

	var addrBytes []byte
	var didBytes []byte
	priv, err := atcrypto.ParsePrivateMultibase(keyStr)
	if err == nil {
		addrBytes = priv.Bytes()
	} else {
		decoded, err := base58.Decode(keyStr[1:])
		if err != nil {
			return nil, fmt.Errorf("invalid authorization key (not a base58btc string)")
		}
		if len(decoded) < 32 {
			return nil, fmt.Errorf("invalid authorization key (too short)")
		}
		addrBytes = decoded[:32]
		didBytes = decoded[32:]
		priv, err = atcrypto.ParsePrivateBytesK256(addrBytes)
		if err != nil {
			return nil, fmt.Errorf("invalid authorization key (not valid atproto): %w", err)
		}
	}

	key, _ := secp256k1.PrivKeyFromBytes(addrBytes)
	if key == nil {
		return nil, fmt.Errorf("invalid authorization key (not valid secp256k1)")
	}
	var signer crypto.Signer = key.ToECDSA()
	pub, err := priv.PublicKey()
	if err != nil {
		return nil, fmt.Errorf("invalid authorization key (could not parse as atproto): %w", err)
	}
	did := string(didBytes)

	if did != "" {
		if pdsProof {
			// Each request holds the account itself, however many overlap.
			if err := a.ATSync.AuthorizeStreamKey(ctx, did, pub.DIDKey()); err != nil {
				return nil, fmt.Errorf("could not resolve streamplace key: %w", err)
			}
		} else if loggedIn, err := a.ATSync.LoggedIn(ctx, did); err != nil {
			return nil, fmt.Errorf("could not resolve streamplace key: %w", err)
		} else if !loggedIn {
			// Another request's hold makes did indexable, not a public ingest.
			return nil, fmt.Errorf("could not resolve streamplace key: %w: %s", atproto.ErrRepoNotLocal, did)
		}
		repo, err := a.ATSync.SyncBlueskyRepo(ctx, did, a.Model)
		if err != nil {
			return nil, fmt.Errorf("could not resolve streamplace key: %w", err)
		}
		err = a.CLI.StreamIsAllowed(repo.DID)
		if err != nil {
			return nil, fmt.Errorf("user is not allowed to stream: %w", err)
		}
		signingKey, err := a.Model.GetSigningKey(ctx, pub.DIDKey(), repo.DID)
		if err != nil {
			return nil, fmt.Errorf("signing key not found: %w", err)
		}
		if signingKey == nil {
			return nil, fmt.Errorf("signing key not found")
		}
	} else {
		atkey, err := atproto.ParsePubKey(signer.Public())
		if err != nil {
			return nil, fmt.Errorf("invalid authorization key (not valid secp256k1): %w", err)
		}
		did = atkey.DIDKey()
		err = a.CLI.StreamIsAllowed(did)
		if err != nil {
			return nil, fmt.Errorf("user is not allowed to stream: %w", err)
		}
	}

	ctx = log.WithLogValues(ctx, "did", did)
	err = a.checkBanned(ctx, did)
	if err != nil {
		return nil, err
	}

	mediaSigner, err := media.MakeMediaSigner(ctx, a.CLI, did, signer, a.Model)
	if err != nil {
		return nil, fmt.Errorf("invalid authorization key (not valid secp256k1): %w", err)
	}

	return mediaSigner, nil
}

func (a *StreamplaceAPI) checkBanned(ctx context.Context, did string) error {
	labels, err := a.Model.GetActiveLabels(did)
	if err != nil {
		return fmt.Errorf("failed to get active labels: %w", err)
	}
	if atproto.IsBanned(labels...) {
		log.Error(ctx, "user is banned", "did", did)
		return fmt.Errorf("user is banned")
	}
	return nil
}
