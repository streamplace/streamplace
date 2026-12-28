package spxrpc

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
	"stream.place/streamplace/pkg/aqhttp"
	"stream.place/streamplace/pkg/log"
)

const (
	maxAccountLookups    = 8
	accountLookupTimeout = 2 * time.Second
)

func (s *Server) frontPageDIDs(ctx context.Context, dids []string, cutoff time.Time) ([]string, error) {
	verified, err := s.model.VerifiedAccounts(ctx, dids, s.cli.Labelers, time.Now())
	if err != nil {
		return nil, err
	}
	trusted := make(map[string]bool, len(verified))
	for _, did := range verified {
		trusted[did] = true
	}

	// Bound the whole feed's wait for PLC, even on a cold station.
	lookupCtx, cancel := context.WithTimeout(ctx, accountLookupTimeout)
	defer cancel()
	var group errgroup.Group
	group.SetLimit(maxAccountLookups)
	for i, did := range dids {
		if trusted[did] {
			continue
		}
		group.Go(func() error {
			created := s.accountCreatedAt(lookupCtx, did)
			if created.IsZero() || created.After(cutoff) {
				dids[i] = ""
			}
			return nil
		})
	}
	_ = group.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(dids, func(did string) bool { return did == "" }), nil
}

func (s *Server) accountCreatedAt(ctx context.Context, did string) time.Time {
	if !strings.HasPrefix(did, "did:plc:") {
		return time.Time{}
	}
	if cached, ok := s.accountDates.Get(did); ok {
		return cached.(time.Time)
	}
	if ctx.Err() != nil {
		return time.Time{}
	}

	// A shared lookup must outlive any one viewer, but has its own deadline.
	result := s.accountLookups.DoChan(did, func() (any, error) {
		if cached, ok := s.accountDates.Get(did); ok {
			return cached, nil
		}
		lookupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), accountLookupTimeout)
		defer cancel()
		if err := s.accountSlots.Acquire(lookupCtx, 1); err != nil {
			return time.Time{}, nil
		}
		defer s.accountSlots.Release(1)
		created, err := plcCreatedAt(lookupCtx, s.cli.PLCURL, did)
		if err == nil {
			s.accountDates.SetDefault(did, created)
		} else {
			log.Warn(lookupCtx, "could not determine account creation time", "did", did, "err", err)
			s.accountDates.Set(did, time.Time{}, time.Minute)
		}
		return created, nil
	})
	select {
	case date := <-result:
		return date.Val.(time.Time)
	case <-ctx.Done():
		return time.Time{}
	}
}

func plcCreatedAt(ctx context.Context, directory, did string) (time.Time, error) {
	endpoint, err := url.JoinPath(directory, did, "log/audit")
	if err != nil {
		return time.Time{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return time.Time{}, err
	}
	req.Header.Set("User-Agent", aqhttp.UserAgent)
	res, err := aqhttp.Do(ctx, req)
	if err != nil {
		return time.Time{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return time.Time{}, fmt.Errorf("PLC audit log: %s", res.Status)
	}
	// The first operation is creation. Later handle and PDS changes don't reset age.
	var ops []struct {
		DID       string    `json:"did"`
		CreatedAt time.Time `json:"createdAt"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&ops); err != nil {
		return time.Time{}, err
	}
	if len(ops) == 0 || ops[0].DID != did || ops[0].CreatedAt.IsZero() {
		return time.Time{}, fmt.Errorf("missing creation operation for %s", did)
	}
	return ops[0].CreatedAt, nil
}
