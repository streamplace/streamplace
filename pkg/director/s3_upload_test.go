package director

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
	"stream.place/streamplace/pkg/localdb"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/s3"
)

// A recording applies uploads and cutovers in arrival order, even when an
// earlier segment's archive copy takes longer to prepare than later ones, and
// still applies the ones queued when the session ended.
func TestS3OperationsKeepArrivalOrder(t *testing.T) {
	ss := &StreamSession{started: make(chan struct{}), g: &errgroup.Group{}, s3Uploader: &s3.S3Uploader{}}
	close(ss.started)
	var mu sync.Mutex
	var order []string
	var errs []error
	record := func(ctx context.Context, _ *s3.S3Uploader, data []byte) error {
		mu.Lock()
		defer mu.Unlock()
		order = append(order, string(data))
		errs = append(errs, ctx.Err())
		return nil
	}
	prepare := func(name string, delay time.Duration) func(context.Context) []byte {
		return func(context.Context) []byte {
			time.Sleep(delay)
			return []byte(name)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	ss.s3InOrder(ctx, prepare("first", 50*time.Millisecond), record)
	ss.s3InOrder(ctx, nil, func(ctx context.Context, u *s3.S3Uploader, _ []byte) error { return record(ctx, u, []byte("cutover")) })
	ss.s3InOrder(ctx, prepare("third", 0), record)
	cancel() // the session ends while the operations are still queued
	require.NoError(t, ss.g.Wait())
	require.Equal(t, []string{"first", "cutover", "third"}, order)
	require.Equal(t, []error{nil, nil, nil}, errs, "queued operations reach the uploader after the session ends")
}

type latestLivestream struct {
	model.Model
	latest *model.Livestream
}

func (m *latestLivestream) GetLatestLivestreamForRepo(string) (*model.Livestream, error) {
	return m.latest, nil
}

// A chapter change moves the recording's tag exactly at the segments signed
// under the new livestream record.
func TestRecordingTagsSegmentsWithTheirLivestream(t *testing.T) {
	ctx := context.Background()
	mod := &latestLivestream{latest: &model.Livestream{URI: "at://a"}}
	ss := &StreamSession{mod: mod}
	signedUnder := func(title string) *media.NewSegmentNotification {
		return &media.NewSegmentNotification{
			Segment:  &localdb.Segment{RepoDID: "did:plc:streamer"},
			Metadata: &media.SegmentMetadata{Livestream: &placestream.Livestream{Title: title}},
		}
	}
	require.Equal(t, "at://a", ss.recordingLivestreamURI(ctx, signedUnder("a")))
	mod.latest = &model.Livestream{URI: "at://b"} // the next chapter's record is indexed
	require.Equal(t, "at://a", ss.recordingLivestreamURI(ctx, signedUnder("a")), "segments signed before the change keep their chapter")
	require.Equal(t, "at://b", ss.recordingLivestreamURI(ctx, signedUnder("b")), "the new chapter's first segment is tagged with it")
}
