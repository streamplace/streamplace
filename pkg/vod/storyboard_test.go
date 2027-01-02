package vod

import (
	"context"
	"crypto/sha256"
	"image"
	"image/jpeg"
	"io"
	"math"
	"testing"

	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/test/remote"
)

// The e2e harness's VOD: ~10 minutes of 240p with 1s GOPs, so several sheets
// and a partly filled last one.
func TestGenerateStoryboard(t *testing.T) {
	path := remote.RemoteFixture("3188c071b354f2e548d7f2d332699758e8e3ab1600280e5b07cb67eedc64f274/BigBuckBunny_1sGOP_240p30_NoBframes.mp4")
	warmGST()
	ctx := context.Background()
	store, err := blob.NewFileStore(t.TempDir())
	require.NoError(t, err)
	imported, err := ImportFile(ctx, store, path)
	require.NoError(t, err)
	cid := primaryTrack(imported.Tracks).CID

	_, err = ReadStoryboard(ctx, store, cid)
	require.ErrorIs(t, err, blob.ErrNotFound)
	require.NoError(t, GenerateStoryboard(ctx, store, cid))
	sb, err := ReadStoryboard(ctx, store, cid)
	require.NoError(t, err)

	duration := float64(imported.DurationMS()) / 1000
	require.Equal(t, storyboardMinInterval, sb.Interval)
	require.InDelta(t, math.Ceil(duration/float64(sb.Interval)), sb.Count, 1)
	require.Equal(t, (sb.Count+99)/100, sb.Sheets)
	require.Equal(t, 160, sb.Width)
	require.Equal(t, 90, sb.Height)

	tiles := map[[32]byte]bool{}
	for i := range sb.Sheets {
		r, err := store.Open(ctx, StoryboardSheetKey(cid, i))
		require.NoError(t, err)
		img, err := jpeg.Decode(io.NewSectionReader(r, 0, r.Size()))
		require.NoError(t, r.Close())
		require.NoError(t, err)
		require.Equal(t, image.Rect(0, 0, sb.Cols*sb.Width, sb.Rows*sb.Height), img.Bounds())
		for local := range sb.Cols * sb.Rows {
			if i*sb.Cols*sb.Rows+local >= sb.Count {
				require.Less(t, tileLuma(img, sb, local), 8.0, "padding tile %d of sheet %d is blank", local, i)
				continue
			}
			tiles[tileHash(img, sb, local)] = true
		}
	}
	// A frame repeated across most tiles means they were misplaced.
	require.Greater(t, len(tiles), sb.Count/2)

	// With the picture cut out of a passage, that passage is black and the rest
	// is what it was, though they decode with different init segments.
	const from, to = 20_000, 24_000
	meta, err := readMetafile(ctx, store, cid)
	require.NoError(t, err)
	meta.SourceDID = "did:plc:alice"
	require.NoError(t, writeMetafile(ctx, store, cid, meta))
	rd := &Redaction{
		Recordings: &Recordings{Store: store}, DID: "did:plc:alice", Mode: constants.RedactModeVideo,
		Hit: func(_ MetafileSegment, startMS, endMS int64) bool { return startMS < to && endMS > from },
	}
	redacted, err := rd.Blob(ctx, nil, cid)
	require.NoError(t, err)
	require.NoError(t, GenerateStoryboard(ctx, store, redacted[0].CID))
	sheet := func(cid string) image.Image {
		r, err := store.Open(ctx, StoryboardSheetKey(cid, 0))
		require.NoError(t, err)
		defer r.Close()
		img, err := jpeg.Decode(io.NewSectionReader(r, 0, r.Size()))
		require.NoError(t, err)
		return img
	}
	was, now := sheet(cid), sheet(redacted[0].CID)
	for local := range sb.Cols * sb.Rows {
		if ms := local * sb.Interval * 1000; ms >= from && ms < to {
			require.Greater(t, tileLuma(was, sb, local), 20.0)
			require.Less(t, tileLuma(now, sb, local), 8.0, "tile %d", local)
		} else {
			require.InDelta(t, tileLuma(was, sb, local), tileLuma(now, sb, local), 1, "tile %d", local)
		}
	}
}

func tileRect(sb *Storyboard, local int) image.Rectangle {
	x, y := (local%sb.Cols)*sb.Width, (local/sb.Cols)*sb.Height
	return image.Rect(x, y, x+sb.Width, y+sb.Height)
}

func tileLuma(img image.Image, sb *Storyboard, local int) float64 {
	var sum float64
	rect := tileRect(sb, local)
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		for x := rect.Min.X; x < rect.Max.X; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			sum += float64(r+g+b) / 3 / 257
		}
	}
	return sum / float64(rect.Dx()*rect.Dy())
}

func tileHash(img image.Image, sb *Storyboard, local int) [32]byte {
	h := sha256.New()
	rect := tileRect(sb, local)
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		for x := rect.Min.X; x < rect.Max.X; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			h.Write([]byte{byte(r >> 8), byte(g >> 8), byte(b >> 8)})
		}
	}
	return [32]byte(h.Sum(nil))
}
