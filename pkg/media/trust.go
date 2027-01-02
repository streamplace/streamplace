package media

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"stream.place/streamplace/pkg/atproto"
	c2patypes "stream.place/streamplace/pkg/c2patypes"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/model"
)

// TrustContext describes the source media whose derived tracks are evaluated.
type TrustContext struct {
	SourceDID         string   // original creator DID
	SourceTrustedDIDs []string // per-streamer trustedTranscoders from S2PA distributionPolicy
}

// TranscodeTrust decides whether a transcoder identity (repo DID or S2PA
// signing did:key) is trusted to produce alternate encodings for tc.
type TranscodeTrust interface {
	IsTrustedDID(ctx context.Context, transcoderDID string, tc TrustContext) (bool, error)
	VerifyKey(ctx context.Context, signingKeyDID string, tc TrustContext) error
}

// DefaultTranscodeTrust trusts the creator, this node's station, any per-streamer
// distributionPolicy.trustedTranscoders, and node-level --trusted-transcoders.
type DefaultTranscodeTrust struct {
	CLI          *config.CLI
	Model        model.Model
	ATSync       *atproto.ATProtoSynchronizer
	Directory    func() identity.Directory
	OwnSignerKey func() (string, error)
}

func (t *DefaultTranscodeTrust) IsTrustedDID(ctx context.Context, transcoderDID string, tc TrustContext) (bool, error) {
	if transcoderDID == "" {
		return false, nil
	}
	if tc.SourceDID != "" && transcoderDID == tc.SourceDID {
		return true, nil
	}
	if t.CLI != nil {
		if t.CLI.ServerHost != "" && transcoderDID == t.CLI.ServerDID() {
			return true, nil
		}
		if t.CLI.BroadcasterHost != "" && transcoderDID == t.CLI.BroadcasterDID() {
			return true, nil
		}
		if slices.Contains(t.CLI.TrustedTranscoders, transcoderDID) {
			return true, nil
		}
	}
	if slices.Contains(tc.SourceTrustedDIDs, transcoderDID) {
		return true, nil
	}
	return false, nil
}

func (t *DefaultTranscodeTrust) VerifyKey(ctx context.Context, signingKeyDID string, tc TrustContext) error {
	if signingKeyDID == "" {
		return fmt.Errorf("%w: missing signing key", ErrUntrustedTranscoder)
	}
	// This node's own station signing key.
	if t.OwnSignerKey != nil {
		if own, err := t.OwnSignerKey(); err == nil && own == signingKeyDID {
			return nil
		}
	}
	// The creator's own signing key (direct did:key or place.stream.key).
	if tc.SourceDID != "" {
		if strings.HasPrefix(tc.SourceDID, constants.DID_KEY_PREFIX) {
			if tc.SourceDID == signingKeyDID {
				return nil
			}
		} else if t.Model != nil {
			if t.ATSync != nil {
				if _, err := t.ATSync.SyncBlueskyRepoCached(ctx, tc.SourceDID); err != nil {
					return err
				}
			}
			signingKey, err := t.Model.GetSigningKey(ctx, signingKeyDID, tc.SourceDID)
			if err != nil {
				return err
			}
			if signingKey != nil {
				return nil
			}
		}
	}
	candidates := t.trustedDIDCandidates(tc)
	var dir identity.Directory
	if t.Directory != nil {
		dir = t.Directory()
	} else if t.ATSync != nil {
		dir = t.ATSync.IdentityDirectory()
	}
	var unresolved []string
	for _, trusted := range candidates {
		if strings.HasPrefix(trusted, constants.DID_KEY_PREFIX) {
			if trusted == signingKeyDID {
				return nil
			}
			continue
		}
		if dir == nil {
			continue
		}
		ident, err := dir.LookupDID(ctx, syntax.DID(trusted))
		if err == nil {
			var pub atcrypto.PublicKey
			if pub, err = ident.PublicKey(); err == nil && pub.DIDKey() == signingKeyDID {
				return nil
			}
		}
		if err != nil {
			unresolved = append(unresolved, fmt.Sprintf("%s (%s)", trusted, err))
		}
	}
	if len(unresolved) > 0 {
		return fmt.Errorf("%w: signed by %s, trusted neither by %s nor by this node, whose trusted transcoders %s could not be resolved", ErrUntrustedTranscoder, signingKeyDID, tc.SourceDID, strings.Join(unresolved, ", "))
	}
	return fmt.Errorf("%w: signed by %s, a transcoder trusted neither by %s nor by this node", ErrUntrustedTranscoder, signingKeyDID, tc.SourceDID)
}

func (t *DefaultTranscodeTrust) trustedDIDCandidates(tc TrustContext) []string {
	var out []string
	add := func(did string) {
		if did != "" && !slices.Contains(out, did) {
			out = append(out, did)
		}
	}
	for _, did := range tc.SourceTrustedDIDs {
		add(did)
	}
	if t.CLI != nil {
		for _, did := range t.CLI.TrustedTranscoders {
			add(did)
		}
		if t.CLI.ServerHost != "" {
			add(t.CLI.ServerDID())
		}
		if t.CLI.BroadcasterHost != "" {
			add(t.CLI.BroadcasterDID())
		}
	}
	return out
}

// HasC2PAAction reports whether mani carries the given C2PA action (e.g. "c2pa.transcoded").
func HasC2PAAction(mani *c2patypes.Manifest, want string) bool {
	if mani == nil {
		return false
	}
	for _, a := range mani.Assertions {
		if a.Label != C2PAActionsV2Label && a.Label != "c2pa.actions" {
			continue
		}
		data, ok := a.Data.(map[string]any)
		if !ok {
			continue
		}
		actions, ok := data["actions"].([]any)
		if !ok {
			continue
		}
		for _, raw := range actions {
			am, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if act, ok := am["action"].(string); ok && act == want {
				return true
			}
		}
	}
	return false
}
