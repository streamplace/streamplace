package statedb

import (
	"errors"
	"fmt"
	"time"

	"github.com/streamplace/oatproxy/pkg/oatproxy"
	"gorm.io/gorm"
	"stream.place/streamplace/pkg/atproto/oauthscope"
	"stream.place/streamplace/pkg/spaces"
)

// abandonedOAuthSessionAge is how long a session that never logged anyone in
// is kept: far longer than any login takes.
const abandonedOAuthSessionAge = time.Hour

// CreateOAuthSession stores the session a new pushed authorization request
// starts. Those come without authentication (the web app makes one for every
// logged-out visitor, for QR login), so it also drops sessions that never
// logged anyone in: no downstream tokens and no upstream session of their
// own, untouched for over abandonedOAuthSessionAge.
func (state *StatefulDB) CreateOAuthSession(id string, session *oatproxy.OAuthSession) error {
	err := state.DB.
		Where("downstream_access_token = '' AND upstream_refresh_token = '' AND updated_at < ?", time.Now().Add(-abandonedOAuthSessionAge)).
		Delete(&oatproxy.OAuthSession{}).Error
	if err != nil {
		return fmt.Errorf("failed to prune abandoned oauth sessions: %w", err)
	}
	return state.DB.Create(session).Error
}

func (state *StatefulDB) LoadOAuthSession(id string) (*oatproxy.OAuthSession, error) {
	var session oatproxy.OAuthSession
	if err := state.DB.Where("downstream_dpop_jkt = ?", id).First(&session).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	if session.Status() != oatproxy.OAuthSessionStateReady && session.Status() != oatproxy.OAuthSessionStateReadyUpstream {
		return &session, nil
	}
	// A delegated session is bound to the station, not the user's actual PDS.
	// The real PDS remains authoritative in the indexed repo.
	if state.CLI != nil && state.CLI.UpstreamStation != "" {
		return &session, nil
	}
	r, err := state.model.GetRepo(session.DID)
	if err != nil {
		return nil, fmt.Errorf("failed to get repo: %w", err)
	}
	if r == nil {
		// Login is persisted before the asynchronous initial repo sync.
		return &session, nil
	}
	if r.PDS != session.PDSUrl {
		return nil, fmt.Errorf("pds mismatch (old: %s, new: %s): please log in again", session.PDSUrl, r.PDS)
	}
	return &session, nil
}

func (state *StatefulDB) UpdateOAuthSession(id string, session *oatproxy.OAuthSession) error {
	res := state.DB.Model(&oatproxy.OAuthSession{}).Where("downstream_dpop_jkt = ?", id).Updates(session)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errors.New("no rows affected")
	}
	return nil
}

func (state *StatefulDB) ListOAuthSessions() ([]oatproxy.OAuthSession, error) {
	var sessions []oatproxy.OAuthSession
	if err := state.DB.Find(&sessions).Error; err != nil {
		return nil, err
	}
	return sessions, nil
}

// rootSessionsForDID selects the DID's valid sessions that hold their own
// upstream session. Linked sessions (QR logins) borrow a root's upstream
// session, so acting as the user server-side goes through the root.
func (state *StatefulDB) rootSessionsForDID(did string) *gorm.DB {
	return state.DB.Where("repo_did = ? AND revoked_at IS NULL AND (upstream_jkt IS NULL OR upstream_jkt = '')", did).Order("updated_at DESC")
}

func (state *StatefulDB) GetSessionByDID(did string) (*oatproxy.OAuthSession, error) {
	var session oatproxy.OAuthSession
	if err := state.rootSessionsForDID(did).First(&session).Error; err != nil {
		return nil, err
	}
	return &session, nil
}

// HasSession reports whether statedb holds a non-revoked OAuth session for did.
func (state *StatefulDB) HasSession(did string) bool {
	session, err := state.GetSessionByDID(did)
	return err == nil && session != nil
}

// ErrNoSessionWithScope means the user has valid sessions, but none of them
// was granted the required scope — i.e. they declined those permissions on
// every device they're logged in on.
var ErrNoSessionWithScope = errors.New("no session with required scope")

// GetSessionByDIDWithScope returns the most recently used valid session for
// the DID that was granted every scope value in scope (space-separated).
// Sessions from before scope tracking count as full grants.
func (state *StatefulDB) GetSessionByDIDWithScope(did string, scope string) (*oatproxy.OAuthSession, error) {
	var sessions []oatproxy.OAuthSession
	if err := state.rootSessionsForDID(did).Find(&sessions).Error; err != nil {
		return nil, err
	}
	if len(sessions) == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	for i := range sessions {
		if oauthscope.SessionGrants(sessions[i].GrantedScope(), scope) {
			return &sessions[i], nil
		}
	}
	return nil, fmt.Errorf("%w: did=%s scope=%s", ErrNoSessionWithScope, did, scope)
}

// GetSpaceSession returns the most recently used valid session for the DID
// that was granted their personal space, or nil when there is none.
func (state *StatefulDB) GetSpaceSession(did string) (*oatproxy.OAuthSession, error) {
	var sessions []oatproxy.OAuthSession
	if err := state.DB.Where("repo_did = ? AND revoked_at IS NULL", did).Order("updated_at DESC").Find(&sessions).Error; err != nil {
		return nil, err
	}
	for i := range sessions {
		if spaces.Granted(sessions[i].GrantedScope()) {
			return &sessions[i], nil
		}
	}
	return nil, nil
}
