package atproto

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/bluesky-social/indigo/xrpc"
	"stream.place/streamplace/pkg/aqtime"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/placestream"
)

// ErrRepoNotLocal prevents upstream-mode discovery or scraping of accounts
// that have not successfully authenticated to this node.
var ErrRepoNotLocal = errors.New("repo has no authenticated local session")

func (atsync *ATProtoSynchronizer) upstreamMode() bool {
	return atsync.CLI != nil && atsync.CLI.UpstreamStation != ""
}

// indexingDID authorizes before identity resolution or a cache hit. Resolve
// local handles to the persisted DID so a handle reassignment cannot authorize
// scraping a different remote account.
func (atsync *ATProtoSynchronizer) indexingDID(ctx context.Context, identifier string) (string, error) {
	if !atsync.upstreamMode() {
		return identifier, nil
	}
	atsync.streamKeyMu.Lock()
	held := atsync.streamKeys[identifier] > 0
	atsync.streamKeyMu.Unlock()
	if held {
		return identifier, nil
	}
	if atsync.StatefulDB == nil {
		return "", fmt.Errorf("%w: %s", ErrRepoNotLocal, identifier)
	}
	did, err := atsync.StatefulDB.IndexingDID(ctx, identifier)
	if err != nil {
		return "", fmt.Errorf("failed to check local OAuth session: %w", err)
	}
	// Identity events can rename an already indexed user before the OAuth
	// session's cached handle changes. The index may supply the DID, but only
	// the persisted session can authorize it.
	if did == "" && !strings.HasPrefix(identifier, "did:") && atsync.Model != nil {
		repo, err := atsync.Model.GetRepoByHandleOrDID(identifier)
		if err != nil {
			return "", fmt.Errorf("failed to look up local handle: %w", err)
		}
		if repo != nil {
			did, err = atsync.StatefulDB.IndexingDID(ctx, repo.DID)
			if err != nil {
				return "", fmt.Errorf("failed to check local OAuth session: %w", err)
			}
		}
	}
	if did == "" {
		return "", fmt.Errorf("%w: %s", ErrRepoNotLocal, identifier)
	}
	return did, nil
}

// LoggedIn reports whether did may stream without proving its key to its PDS:
// any account off upstream mode, only a locally logged-in one on it.
func (atsync *ATProtoSynchronizer) LoggedIn(ctx context.Context, did string) (bool, error) {
	if !atsync.upstreamMode() {
		return true, nil
	}
	session, err := atsync.StatefulDB.IndexingDID(ctx, did)
	if err != nil {
		return false, fmt.Errorf("failed to check local OAuth session: %w", err)
	}
	return session != "", nil
}

// AuthorizeStreamKey makes did indexable like a logged-in account until ctx
// ends, once did's own PDS lists signingKey in a place.stream.key record. It
// does nothing for a LoggedIn did.
func (atsync *ATProtoSynchronizer) AuthorizeStreamKey(ctx context.Context, did, signingKey string) error {
	if loggedIn, err := atsync.LoggedIn(ctx, did); err != nil || loggedIn {
		return err
	}
	parsed, err := syntax.ParseDID(did)
	if err != nil {
		return fmt.Errorf("stream key names no DID: %w", err)
	}
	ident, err := atsync.IdentityDirectory().LookupDID(ctx, parsed)
	if err != nil {
		return fmt.Errorf("failed to resolve %s: %w", did, err)
	}
	xrpcc := xrpc.Client{Host: ident.PDSEndpoint(), Client: SyncHTTPClient}
	if xrpcc.Host == "" {
		return fmt.Errorf("no PDS endpoint found for %s", did)
	}
	// A PDS answers for one repo; a record it files under another is not a grant.
	prefix := fmt.Sprintf("at://%s/%s/", did, constants.PLACE_STREAM_KEY)
	params := map[string]any{"repo": did, "collection": constants.PLACE_STREAM_KEY, "limit": 100}
	for {
		var out listRecordsOut
		if err := xrpcc.Do(ctx, xrpc.Query, "", "com.atproto.repo.listRecords", params, nil, &out); err != nil {
			return fmt.Errorf("failed to list stream keys of %s: %w", did, err)
		}
		for _, r := range out.Records {
			var rec placestream.Key
			if err := json.Unmarshal(r.Value, &rec); err != nil || rec.SigningKey != signingKey || !strings.HasPrefix(r.Uri, prefix) {
				continue
			}
			created, err := aqtime.FromString(rec.CreatedAt)
			if err != nil {
				continue
			}
			// Indexed here too: a repo row left by an earlier login may predate the key.
			if err := atsync.Model.UpdateSigningKey(&model.SigningKey{URI: r.Uri, DID: signingKey, RepoDID: did, CreatedAt: created.Time()}); err != nil {
				return fmt.Errorf("failed to index stream key: %w", err)
			}
			atsync.holdStreamKey(did, 1)
			context.AfterFunc(ctx, func() { atsync.holdStreamKey(did, -1) })
			return nil
		}
		if out.Cursor == "" || len(out.Records) == 0 {
			return fmt.Errorf("%s publishes no stream key %s", did, signingKey)
		}
		params["cursor"] = out.Cursor
	}
}

// holdStreamKey counts one more or one fewer authorized request for did and
// wakes the upstream firehose to subscribe or unsubscribe it.
func (atsync *ATProtoSynchronizer) holdStreamKey(did string, n int) {
	atsync.streamKeyMu.Lock()
	if atsync.streamKeys == nil {
		atsync.streamKeys = map[string]int{}
	}
	if atsync.streamKeys[did] += n; atsync.streamKeys[did] == 0 {
		delete(atsync.streamKeys, did)
	}
	atsync.streamKeyMu.Unlock()
	atsync.Bus.Publish(OAuthSessionTopic, nil)
}

// streamKeyDIDs lists the DIDs with an authorized stream-key request open.
func (atsync *ATProtoSynchronizer) streamKeyDIDs() []string {
	atsync.streamKeyMu.Lock()
	defer atsync.streamKeyMu.Unlock()
	return slices.Collect(maps.Keys(atsync.streamKeys))
}

func (atsync *ATProtoSynchronizer) indexEventAllowed(ctx context.Context, did string) bool {
	_, err := atsync.indexingDID(ctx, did)
	if err == nil {
		return true
	}
	if !errors.Is(err, ErrRepoNotLocal) {
		log.Error(ctx, "failed to authorize indexed event", "did", did, "err", err)
	}
	return false
}
