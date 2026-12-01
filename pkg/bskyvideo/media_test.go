package bskyvideo

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/blob"
)

func requireMediaCLI(t *testing.T) {
	t.Helper()
	for _, program := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(program); err != nil {
			t.Skipf("%s not on PATH", program)
		}
	}
}

func TestCanonicalizeAnimatedGIF(t *testing.T) {
	requireMediaCLI(t)
	dir := t.TempDir()
	input := filepath.Join(dir, "upload") // the HTTP spool has no extension
	output := filepath.Join(dir, "canonical.mp4")
	f, err := os.Create(input)
	require.NoError(t, err)
	frame := image.NewPaletted(image.Rect(0, 0, 161, 2000), color.Palette{color.White, color.Black})
	second := image.NewPaletted(frame.Rect, frame.Palette)
	for i := range second.Pix {
		second.Pix[i] = 1
	}
	require.NoError(t, gif.EncodeAll(f, &gif.GIF{Image: []*image.Paletted{frame, second}, Delay: []int{20, 30}, LoopCount: 0}))
	require.NoError(t, f.Close())

	require.ErrorIs(t, canonicalize(t.Context(), input, output, 100*time.Millisecond), errInvalidVideo)
	require.NoError(t, canonicalize(t.Context(), input, output, time.Second))
	info, err := probeVideo(t.Context(), output, time.Second)
	require.NoError(t, err)
	require.Equal(t, -1, info.audio)
	require.Equal(t, 1920, info.height)
	require.InDelta(t, 161.0/2000, float64(info.width)/float64(info.height), .001)
	require.InDelta(t, 0.5, info.duration, 0.04, "encode one animation cycle, including the last frame's delay")
	codecs, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=codec_name", "-of", "csv=p=0", output).Output()
	require.NoError(t, err)
	require.Equal(t, "h264", strings.TrimSpace(string(codecs)))
	data, err := os.ReadFile(output)
	require.NoError(t, err)
	moov, mdat := bytes.Index(data, []byte("moov")), bytes.Index(data, []byte("mdat"))
	require.NotEqual(t, -1, moov)
	require.Greater(t, mdat, moov, "faststart must put metadata ahead of the media")
}

func TestCanonicalizeRecordingWithoutDuration(t *testing.T) {
	requireMediaCLI(t)
	dir := t.TempDir()
	// Like browser MediaRecorder, a non-seekable WebM has no duration header.
	video, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=size=64x64:rate=10",
		"-t", "0.5", "-an", "-threads:v", "1", "-c:v", "libvpx", "-live", "1", "-f", "webm", "pipe:1").Output()
	require.NoError(t, err)
	input, output := filepath.Join(dir, "recording"), filepath.Join(dir, "canonical.mp4")
	require.NoError(t, os.WriteFile(input, video, 0o600))
	require.ErrorIs(t, canonicalize(t.Context(), input, output, 100*time.Millisecond), errInvalidVideo)
	require.NoError(t, canonicalize(t.Context(), input, output, time.Second))
}

func TestCanonicalizeRejectsManifest(t *testing.T) {
	requireMediaCLI(t)
	dir := t.TempDir()
	input := filepath.Join(dir, "input")
	require.NoError(t, os.WriteFile(input, []byte("#EXTM3U\n#EXT-X-TARGETDURATION:5\n#EXTINF:5,\nvideo.ts\n#EXT-X-ENDLIST\n"), 0o600))
	require.ErrorIs(t, canonicalize(t.Context(), input, filepath.Join(dir, "out.mp4"), time.Minute), errInvalidVideo)
}

type interruptedPublication struct{ blob.Store }

var errInterruptedWrite = errors.New("interrupted blob write")

func (s interruptedPublication) NewWriter(ctx context.Context, key, mime string) (blob.Writer, error) {
	if strings.HasSuffix(key, "/thumbnail.jpg") {
		return nil, errInterruptedWrite
	}
	return s.Store.NewWriter(ctx, key, mime)
}

func TestRenderPublishesCompleteImmutableRenditions(t *testing.T) {
	requireMediaCLI(t)
	input := filepath.Join(t.TempDir(), "source.mp4")
	cmd := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=size=1080x1920:rate=10", "-f", "lavfi", "-i", "sine",
		"-t", "0.4", "-threads:v", "2", "-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", input)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	store, err := blob.NewFileStore(t.TempDir())
	require.NoError(t, err)
	const did, cid = "did:example:alice", "object"
	prefix := "bskyvideo/" + did + "/" + cid + "/"
	ctx := t.Context()
	require.ErrorIs(t, render(ctx, interruptedPublication{store}, did, cid, input, time.Second), errInterruptedWrite)
	_, err = store.Open(ctx, prefix+"playlist.m3u8")
	require.ErrorIs(t, err, blob.ErrNotFound, "never expose a master pointing into a failed publication")
	require.NoError(t, render(ctx, store, did, cid, input, time.Second))
	load := func(path string) []byte {
		r, err := store.Open(ctx, prefix+path)
		require.NoError(t, err)
		defer r.Close()
		data, err := io.ReadAll(io.NewSectionReader(r, 0, r.Size()))
		require.NoError(t, err)
		return data
	}
	master := string(load("playlist.m3u8"))
	for _, variant := range []string{"360p", "720p", "1080p"} {
		name := variant + "/video.m3u8"
		require.Contains(t, master, name)
		playlist := string(load(name))
		require.Contains(t, playlist, "#EXT-X-PLAYLIST-TYPE:VOD")
		require.Contains(t, playlist, "#EXT-X-ENDLIST")
		require.NotContains(t, playlist, "#EXT-X-TARGETDURATION:0\n")
		for line := range strings.SplitSeq(playlist, "\n") {
			if strings.HasSuffix(line, ".ts") {
				require.NotEmpty(t, load(variant+"/"+line))
			}
		}
	}
	require.Contains(t, master, "RESOLUTION=1080x1920")
	thumb, err := jpeg.DecodeConfig(bytes.NewReader(load("thumbnail.jpg")))
	require.NoError(t, err)
	require.Greater(t, thumb.Height, thumb.Width)
	require.NoError(t, os.Remove(input))
	require.NoError(t, render(ctx, store, did, cid, input, time.Second), "a published master is immutable, even when the source has gone")
}
