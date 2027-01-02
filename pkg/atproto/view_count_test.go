package atproto

import (
	"bytes"
	"fmt"
	"io"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/placestream"
)

const viewCountTestRKey = "3lmsg000000000"

type viewCountCBORRecord interface {
	MarshalCBOR(io.Writer) error
}

func handleViewCountTestRecord(t *testing.T, atsync *ATProtoSynchronizer, publisher, collection string, rec viewCountCBORRecord) error {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, rec.MarshalCBOR(&buf))
	recCBOR := buf.Bytes()
	return atsync.handleCreateUpdate(t.Context(), publisher, syntax.RecordKey(viewCountTestRKey), &recCBOR, "test-cid", syntax.NSID(collection), false, false, "3lprev0000000")
}

func TestLiveViewerCountValidatesReporterAndCount(t *testing.T) {
	atsync, _, bus := offlineSynchronizer(t)
	publisher := "did:plc:cccccccccccccccccccccccc"
	target := "did:plc:bbbbbbbbbbbbbbbbbbbbbbbb"
	rec := &placestream.LiveViewerCount{
		Streamer: target,
		Server:   "did:plc:dddddddddddddddddddddddd",
		Count:    1000000,
	}

	require.NoError(t, handleViewCountTestRecord(t, atsync, publisher, constants.PLACE_STREAM_LIVE_VIEWERCOUNT, rec))
	require.Zero(t, bus.GetViewerCount(target), "a publisher must not impersonate another server")

	rec.Server = publisher
	rec.Count = 7
	require.NoError(t, handleViewCountTestRecord(t, atsync, publisher, constants.PLACE_STREAM_LIVE_VIEWERCOUNT, rec))
	require.Equal(t, 7, bus.GetViewerCount(target))

	rec.Count = -1
	require.NoError(t, handleViewCountTestRecord(t, atsync, publisher, constants.PLACE_STREAM_LIVE_VIEWERCOUNT, rec))
	require.Equal(t, 7, bus.GetViewerCount(target), "a negative report must not replace the last valid count")
}

func TestLiveViewerCountSkipsOwnReport(t *testing.T) {
	atsync, _, bus := offlineSynchronizer(t)
	atsync.CLI.ServerHost = "server.example"
	publisher := atsync.CLI.ServerDID()
	target := "did:plc:bbbbbbbbbbbbbbbbbbbbbbbb"
	rec := &placestream.LiveViewerCount{Streamer: target, Server: publisher, Count: 9}

	require.NoError(t, handleViewCountTestRecord(t, atsync, publisher, constants.PLACE_STREAM_LIVE_VIEWERCOUNT, rec))
	require.Zero(t, bus.GetViewerCount(target), "the local count must not be added to its federated copy")
}

func TestMediaViewCountRejectsNegativeCount(t *testing.T) {
	atsync, mod, _ := offlineSynchronizer(t)
	publisher := "did:plc:cccccccccccccccccccccccc"
	video := "at://did:plc:bbbbbbbbbbbbbbbbbbbbbbbb/place.stream.video/3lvideo0000000"
	rec := &placestream.MediaViewCount{
		Video:       video,
		Count:       -1,
		WindowStart: "2024-01-01T00:00:00.000Z",
		WindowEnd:   "2024-01-02T00:00:00.000Z",
		IndexedAt:   "2024-01-02T00:00:00.000Z",
	}
	uri := fmt.Sprintf("at://%s/%s/%s", publisher, constants.PLACE_STREAM_MEDIA_VIEW_COUNT, viewCountTestRKey)

	require.NoError(t, handleViewCountTestRecord(t, atsync, publisher, constants.PLACE_STREAM_MEDIA_VIEW_COUNT, rec))
	row, err := mod.GetMediaViewCountByURI(t.Context(), uri)
	require.NoError(t, err)
	require.Nil(t, row)

	rec.Count = 3
	require.NoError(t, handleViewCountTestRecord(t, atsync, publisher, constants.PLACE_STREAM_MEDIA_VIEW_COUNT, rec))
	row, err = mod.GetMediaViewCountByURI(t.Context(), uri)
	require.NoError(t, err)
	require.NotNil(t, row)
	require.Equal(t, int64(3), row.Count)
}
