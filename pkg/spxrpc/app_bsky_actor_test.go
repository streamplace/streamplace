package spxrpc

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/patrickmn/go-cache"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/config"
)

func TestSearchActorsTypeaheadProxiesAndCaches(t *testing.T) {
	requests := make(chan *http.Request, 2)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r
		fmt.Fprint(w, `{"actors":[{"did":"did:plc:alice","handle":"alice.example"}]}`)
	}))
	defer upstream.Close()
	s := &Server{
		cli:            &config.CLI{TypeaheadURL: upstream.URL, BroadcasterHost: "node.example"},
		TypeaheadCache: cache.New(time.Minute, time.Minute),
	}
	for range 2 {
		out, err := s.handleAppBskyActorSearchActorsTypeahead(t.Context(), 3, "ali", "")
		require.NoError(t, err)
		require.Len(t, out.Actors, 1)
		require.Equal(t, "alice.example", out.Actors[0].Handle)
	}
	require.Len(t, requests, 1)
	r := <-requests
	require.Equal(t, "/xrpc/app.bsky.actor.searchActorsTypeahead?limit=3&q=ali", r.URL.String())
	require.Equal(t, "node.example", r.Header.Get("X-Client"))
}

func TestSearchActorsTypeaheadParams(t *testing.T) {
	for _, tc := range []struct {
		name, q, term string
		limit         int
		want          string
	}{
		{"default limit", "ali", "", 0, "limit=10&q=ali"},
		{"limit capped", "ali", "", 500, "limit=100&q=ali"},
		{"deprecated term", "", "ali", 3, "limit=3&q=ali"},
		{"empty query", "", "", 3, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var queries []string
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				queries = append(queries, r.URL.RawQuery)
				fmt.Fprint(w, `{"actors":[{"did":"did:plc:alice","handle":"alice.example"}]}`)
			}))
			defer upstream.Close()
			s := &Server{
				cli:            &config.CLI{TypeaheadURL: upstream.URL},
				TypeaheadCache: cache.New(time.Minute, time.Minute),
			}
			out, err := s.handleAppBskyActorSearchActorsTypeahead(t.Context(), tc.limit, tc.q, tc.term)
			require.NoError(t, err)
			if tc.want == "" {
				require.NotNil(t, out.Actors)
				require.Empty(t, out.Actors)
				require.Empty(t, queries)
				return
			}
			require.Len(t, out.Actors, 1)
			require.Equal(t, []string{tc.want}, queries)
		})
	}
}
