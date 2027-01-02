package model

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/placestream"
)

func TestClipGateListFiltering(t *testing.T) {
	ctx := context.Background()
	m, err := MakeDB(":memory:")
	require.NoError(t, err)

	const (
		streamerDID = "did:plc:streamer1234567890abcdef"
		clipperDID  = "did:plc:clipper1234567890abcdefg"
		malloryDID  = "did:plc:mallory1234567890abcdefg"
		vodURI      = "at://" + streamerDID + "/place.stream.video/3lparent00001"
		vodClipURI  = "at://" + clipperDID + "/place.stream.video/3lclip0000001"
		liveClipURI = "at://" + clipperDID + "/place.stream.video/3lclip0000002"
	)

	vodRec := placestream.Video{
		Title:      "Streamer VOD",
		DurationMs: 60000,
		CreatedAt:  time.Now().UTC().Format(time.RFC3339),
		Source: placestream.Video_Source{
			MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{
				Tracks: []comatproto.RepoStrongRef{{Uri: "at://" + streamerDID + "/place.stream.media.track/3ltrack1", Cid: "bafyref"}},
			},
		},
	}
	require.NoError(t, m.UpsertVideo(ctx, vodRec, parseURI(t, vodURI)))

	vodClipRec := placestream.Video{
		Title:      "Viewer VOD Clip",
		DurationMs: 10000,
		CreatedAt:  time.Now().UTC().Format(time.RFC3339),
		Source: placestream.Video_Source{
			MediaDefs_SourceClip: &placestream.MediaDefs_SourceClip{
				Video: vodURI,
				Start: 1000,
				End:   11000,
			},
		},
	}
	require.NoError(t, m.UpsertVideo(ctx, vodClipRec, parseURI(t, vodClipURI)))

	liveClipRec := placestream.Video{
		Title:      "Viewer Live Clip",
		DurationMs: 8000,
		CreatedAt:  time.Now().UTC().Format(time.RFC3339),
		Source: placestream.Video_Source{
			MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{
				Tracks: []comatproto.RepoStrongRef{{Uri: "at://" + clipperDID + "/place.stream.media.track/3ltrack2", Cid: "bafyref"}},
			},
		},
		Connections: []placestream.Video_Connections_Elem{
			{
				Video_Connection: &placestream.Video_Connection{
					Ref: &comatproto.RepoStrongRef{
						Uri: "at://" + streamerDID + "/place.stream.livestream/3llive0000001",
						Cid: "bafyref",
					},
				},
			},
		},
	}
	require.NoError(t, m.UpsertVideo(ctx, liveClipRec, parseURI(t, liveClipURI)))

	// Unrelated third-party gate in Mallory's repo must NOT hide the clip.
	require.NoError(t, m.CreateClipGate(ctx, &ClipGate{
		URI:        "at://" + malloryDID + "/place.stream.clip.gate/3lgate0000001",
		RKey:       "3lgate0000001",
		CID:        "bafygate1",
		RepoDID:    malloryDID,
		HiddenClip: vodClipURI,
		CreatedAt:  time.Now().UTC(),
	}))
	// Forged gate against the streamer's full VOD must NOT hide the full VOD.
	require.NoError(t, m.CreateClipGate(ctx, &ClipGate{
		URI:        "at://" + streamerDID + "/place.stream.clip.gate/3lgate0000002",
		RKey:       "3lgate0000002",
		CID:        "bafygate2",
		RepoDID:    streamerDID,
		HiddenClip: vodURI,
		CreatedAt:  time.Now().UTC(),
	}))

	list, err := m.GetVideoList(ctx, "", 25, "", "")
	require.NoError(t, err)
	require.Len(t, list.Videos, 3)

	// Authoritative gate in the source streamer's repo hides both clips, and redelivery is idempotent.
	vodGate := &ClipGate{
		URI:        "at://" + streamerDID + "/place.stream.clip.gate/3lgate0000003",
		RKey:       "3lgate0000003",
		CID:        "bafygate3",
		RepoDID:    streamerDID,
		HiddenClip: vodClipURI,
		CreatedAt:  time.Now().UTC(),
	}
	require.NoError(t, m.CreateClipGate(ctx, vodGate))
	require.ErrorIs(t, m.CreateClipGate(ctx, vodGate), ErrAlreadyIndexed)

	liveGateURI := "at://" + streamerDID + "/place.stream.clip.gate/3lgate0000004"
	require.NoError(t, m.CreateClipGate(ctx, &ClipGate{
		URI:        liveGateURI,
		RKey:       "3lgate0000004",
		CID:        "bafygate4",
		RepoDID:    streamerDID,
		HiddenClip: liveClipURI,
		CreatedAt:  time.Now().UTC(),
	}))

	gated, err := m.IsClipGated(ctx, vodClipURI, streamerDID)
	require.NoError(t, err)
	require.True(t, gated)

	list, err = m.GetVideoList(ctx, "", 25, "", "")
	require.NoError(t, err)
	require.Len(t, list.Videos, 1)
	require.Equal(t, vodURI, list.Videos[0].Uri)

	clipperRows, err := m.GetLatestVideosForRepo(ctx, clipperDID, 25)
	require.NoError(t, err)
	require.Empty(t, clipperRows)

	// Deleting the gate restores the clip to listings immediately.
	require.NoError(t, m.DeleteClipGate(ctx, liveGateURI))
	list, err = m.GetVideoList(ctx, clipperDID, 25, "", "")
	require.NoError(t, err)
	require.Len(t, list.Videos, 1)
	require.Equal(t, liveClipURI, list.Videos[0].Uri)
	require.NotNil(t, list.Videos[0].SourceStreamerDid)
	require.Equal(t, streamerDID, *list.Videos[0].SourceStreamerDid)
}
