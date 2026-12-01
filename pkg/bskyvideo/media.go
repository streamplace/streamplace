package bskyvideo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/renditions"
)

const (
	// Only self-contained upload formats. In particular, never allow manifest,
	// concat, image-sequence or network inputs. MOV external drefs are off by default.
	mediaFormats = "mov,mp4,m4a,3gp,3g2,mj2,matroska,webm,mpeg,mpegvideo,mpegts,gif"
	maxPixels    = 36 * 1024 * 1024 // includes 8K UHD
	maxMP4Bytes  = 100_000_000
)

var (
	errInvalidVideo  = errors.New("invalid video")
	transcodeSeconds = promauto.NewCounter(prometheus.CounterOpts{
		Name: "streamplace_bsky_video_transcode_seconds_total", Help: "Wall seconds spent in video encoders.",
	})
	storedBytes = promauto.NewCounter(prometheus.CounterOpts{
		Name: "streamplace_bsky_video_stored_bytes_total", Help: "Bytes written to rendition storage.",
	})
)

type mediaInfo struct {
	width, height int
	video, audio  int // absolute stream indexes; audio is -1 for silent video
	duration      float64
}

// A malformed file can generate arbitrarily many diagnostics or MPEG programs.
const mediaOutputLimit = 64 << 10

type mediaOutput []byte

func (b *mediaOutput) Write(p []byte) (int, error) {
	n := min(len(p), mediaOutputLimit-len(*b))
	*b = append(*b, p[:n]...)
	return len(p), nil
}

func runMedia(ctx context.Context, dir, program string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir = dir
	if program == "ffmpeg" {
		start := time.Now()
		defer func() { transcodeSeconds.Add(time.Since(start).Seconds()) }()
	}
	var out, diagnostics mediaOutput
	cmd.Stdout, cmd.Stderr = &out, &diagnostics
	err := cmd.Run()
	if err == nil {
		if len(out) == mediaOutputLimit {
			return nil, fmt.Errorf("%w: excessive media metadata", errInvalidVideo)
		}
		return out, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		detail := strings.TrimSpace(string(diagnostics))
		for _, message := range []string{"Invalid data found", "not on whitelist", "Error while decoding", "corrupt decoded frame", "moov atom not found", "Empty output"} {
			if strings.Contains(detail, message) {
				return nil, fmt.Errorf("%w: undecodable media", errInvalidVideo)
			}
		}
		return nil, fmt.Errorf("%s: %w: %s", program, err, detail)
	}
	return nil, err
}

func mediaInput(input string) []string {
	return []string{"-protocol_whitelist", "file", "-format_whitelist", mediaFormats, "-max_alloc", "134217728",
		"-max_streams", "32", "-max_pixels", strconv.Itoa(maxPixels), "-threads", "2", "-i", "file:" + input}
}

func probeVideo(ctx context.Context, input string, limit time.Duration) (mediaInfo, error) {
	args := []string{"-v", "error", "-of", "json", "-show_streams", "-show_entries", "format=duration"}
	out, err := runMedia(ctx, "", "ffprobe", append(args, mediaInput(input)...)...)
	if err != nil {
		return mediaInfo{}, err
	}
	var data struct {
		Streams []struct {
			Index         int
			CodecType     string `json:"codec_type"`
			Width, Height int
			SAR           string `json:"sample_aspect_ratio"`
			Disposition   struct {
				Attached int `json:"attached_pic"`
				Thumb    int `json:"timed_thumbnails"`
				Still    int `json:"still_image"`
			}
			SideData []struct{ Rotation int } `json:"side_data_list"`
		}
		Format struct{ Duration string }
	}
	if err := json.Unmarshal(out, &data); err != nil {
		return mediaInfo{}, err
	}
	info := mediaInfo{video: -1, audio: -1}
	// Some WebM recorders omit duration. Validate the encoded timeline too;
	// truncating a long upload and treating it as a success is not acceptable.
	if data.Format.Duration != "" && data.Format.Duration != "N/A" {
		info.duration, err = strconv.ParseFloat(data.Format.Duration, 64)
		if err != nil || math.IsNaN(info.duration) || info.duration < 0 || info.duration > limit.Seconds() {
			return mediaInfo{}, fmt.Errorf("%w: duration exceeds limit or is invalid", errInvalidVideo)
		}
	}
	for _, s := range data.Streams {
		if s.CodecType == "audio" && info.audio == -1 {
			info.audio = s.Index
		}
		if s.CodecType != "video" || info.video != -1 || s.Disposition.Attached+s.Disposition.Thumb+s.Disposition.Still != 0 {
			continue
		}
		if s.Width <= 0 || s.Height <= 0 || s.Width > maxPixels/s.Height {
			return mediaInfo{}, fmt.Errorf("%w: unsupported dimensions", errInvalidVideo)
		}
		info.video, info.width, info.height = s.Index, s.Width, s.Height
		if left, right, ok := strings.Cut(s.SAR, ":"); ok {
			n, e1 := strconv.Atoi(left)
			d, e2 := strconv.Atoi(right)
			if e1 == nil && e2 == nil && n > 0 && d > 0 {
				info.width = max(1, int(math.Round(float64(s.Width)*float64(n)/float64(d))))
			}
		}
		for _, side := range s.SideData {
			if side.Rotation%180 != 0 {
				info.width, info.height = info.height, info.width
			}
		}
	}
	if info.video == -1 {
		return mediaInfo{}, fmt.Errorf("%w: missing video stream", errInvalidVideo)
	}
	return info, nil
}

// Fit the display aspect ratio (including rotation and non-square pixels) into
// the oriented bounds. Both dimensions must be even for 4:2:0 encoders.
func (m mediaInfo) fit(long, short int, upscale bool) (int, int) {
	if m.height > m.width {
		long, short = short, long
	}
	scale := min(float64(long)/float64(m.width), float64(short)/float64(m.height))
	if !upscale {
		scale = min(1, scale)
	}
	return max(2, 2*int(math.Round(float64(m.width)*scale/2))), max(2, 2*int(math.Round(float64(m.height)*scale/2)))
}

func encodeInput(input string) []string {
	return append([]string{"-nostdin", "-loglevel", "error", "-y", "-xerror", "-abort_on", "empty_output", "-filter_threads", "2"}, mediaInput(input)...)
}

func (m mediaInfo) tracks() []string {
	args := []string{"-map", fmt.Sprintf("0:%d", m.video)}
	if m.audio >= 0 {
		args = append(args, "-map", fmt.Sprintf("0:%d", m.audio))
	}
	return args
}

func encodeOptions(limit time.Duration) []string {
	return []string{"-map_metadata", "-1", "-map_chapters", "-1", "-c:v", "libx264", "-preset", "veryfast", "-threads:v", "2",
		"-pix_fmt", "yuv420p", "-c:a", "aac", "-b:a", "128k", "-ac", "2", "-ar", "48000",
		"-t", strconv.FormatFloat(limit.Seconds()+1, 'f', 6, 64)}
}

func canonicalize(ctx context.Context, input, output string, maxDuration time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, max(time.Minute, 6*maxDuration))
	defer cancel()
	info, err := probeVideo(ctx, input, maxDuration)
	if err != nil {
		return err
	}
	seconds := info.duration
	if seconds == 0 {
		seconds = maxDuration.Seconds()
	}
	// Reserve space for the VBV buffer, container overhead and audio. Bound
	// the physical output even when an untrusted duration header is wrong.
	rate := int(float64(maxMP4Bytes) * 8 * .90 / (seconds + 1))
	if info.audio >= 0 {
		rate -= 128_000
	}
	rate = min(6_000_000, max(32_000, rate))
	w, h := info.fit(1920, 1920, false)
	args := append(encodeInput(input), info.tracks()...)
	args = append(args, encodeOptions(maxDuration)...)
	args = append(args, "-vf", fmt.Sprintf("scale=%d:%d,setsar=1,fps=30:round=up", w, h), "-crf", "21",
		"-maxrate", strconv.Itoa(rate), "-bufsize", strconv.Itoa(rate), "-movflags", "+faststart", "-fs", strconv.Itoa(maxMP4Bytes), "-f", "mp4", output)
	if _, err := runMedia(ctx, "", "ffmpeg", args...); err != nil {
		return err
	}
	st, err := os.Stat(output)
	if err != nil {
		return err
	}
	if st.Size() >= maxMP4Bytes {
		return fmt.Errorf("%w: processed video exceeds blob size limit", errInvalidVideo)
	}
	_, err = probeVideo(ctx, output, maxDuration)
	return err
}

func render(ctx context.Context, store blob.Store, did, cid, input string, maxDuration time.Duration) error {
	prefix := "bskyvideo/" + did + "/" + cid + "/"
	master := "playlist.m3u8"
	if r, err := store.Open(ctx, prefix+master); err == nil {
		return r.Close()
	} else if !errors.Is(err, blob.ErrNotFound) {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, max(2*time.Minute, 10*maxDuration))
	defer cancel()
	input, err := filepath.Abs(input)
	if err != nil {
		return err
	}
	info, err := probeVideo(ctx, input, maxDuration)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "bskyvideo-render-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	args := encodeInput(input)
	var variants []string
	for _, rung := range renditions.DesiredRenditions {
		switch rung.Name {
		case "360p", "720p":
		case "1080p":
			if min(info.width, info.height) < 1080 {
				continue
			}
		default:
			continue
		}
		i := len(variants)
		w, h := info.fit(int(rung.Width), int(rung.Height), true)
		v := ":v:" + strconv.Itoa(i)
		rate := strconv.Itoa(rung.Bitrate)
		args = append(args, info.tracks()...)
		args = append(args, "-filter"+v, fmt.Sprintf("scale=%d:%d,setsar=1,fps=30:round=up", w, h), "-b"+v, rate, "-maxrate"+v, rate, "-bufsize"+v, rate)
		mapping := fmt.Sprintf("v:%d", i)
		if info.audio >= 0 {
			mapping += fmt.Sprintf(",a:%d", i)
		}
		variants = append(variants, mapping+",name:"+rung.Name)
	}
	args = append(args, encodeOptions(maxDuration)...)
	args = append(args, "-g", "180", "-sc_threshold", "0", "-force_key_frames", "expr:gte(t,n_forced*6)",
		"-f", "hls", "-hls_time", "6", "-hls_playlist_type", "vod", "-hls_flags", "independent_segments",
		"-var_stream_map", strings.Join(variants, " "), "-hls_segment_filename", "%v/segment-%05d.ts", "-master_pl_name", master, "%v/video.m3u8")
	w, h := info.fit(720, 720, false)
	args = append(args, "-map", fmt.Sprintf("0:%d", info.video), "-frames:v", "1", "-threads:v", "1", "-q:v", "3",
		"-vf", fmt.Sprintf("scale=%d:%d,setsar=1", w, h), "-f", "image2", "thumbnail.jpg")
	if _, err := runMedia(ctx, dir, "ffmpeg", args...); err != nil {
		return err
	}
	playlists, err := filepath.Glob(filepath.Join(dir, "*p", "video.m3u8"))
	if err != nil {
		return err
	}
	if len(playlists) != len(variants) {
		return errors.New("incomplete HLS renditions")
	}
	for _, p := range playlists {
		if err := checkVOD(p, maxDuration); err != nil {
			return err
		}
	}
	publish := func(filename, contentType string) error {
		asset, err := filepath.Rel(dir, filename)
		if err != nil {
			return err
		}
		f, err := os.Open(filename)
		if err != nil {
			return err
		}
		defer f.Close()
		writer, err := store.NewWriter(ctx, prefix+filepath.ToSlash(asset), contentType)
		if err != nil {
			return err
		}
		defer writer.Close()
		n, err := io.Copy(writer, f)
		if err != nil {
			return err
		}
		if err := writer.Complete(); err != nil {
			return err
		}
		storedBytes.Add(float64(n))
		return nil
	}
	segments, err := filepath.Glob(filepath.Join(dir, "*p", "*.ts"))
	if err != nil {
		return err
	}
	for _, s := range segments {
		if err := publish(s, "video/mp2t"); err != nil {
			return err
		}
	}
	if err := publish(filepath.Join(dir, "thumbnail.jpg"), "image/jpeg"); err != nil {
		return err
	}
	for _, p := range playlists {
		if err := publish(p, "application/vnd.apple.mpegurl"); err != nil {
			return err
		}
	}
	return publish(filepath.Join(dir, master), "application/vnd.apple.mpegurl")
}

func checkVOD(filename string, maxDuration time.Duration) error {
	data, err := os.ReadFile(filename)
	if err != nil {
		return err
	}
	var total float64
	for line := range strings.SplitSeq(string(data), "\n") {
		if text, ok := strings.CutPrefix(line, "#EXTINF:"); ok {
			value, _, _ := strings.Cut(text, ",")
			seconds, err := strconv.ParseFloat(value, 64)
			if err != nil {
				return fmt.Errorf("reading HLS duration: %w", err)
			}
			total += seconds
		}
	}
	if total <= 0 || total > maxDuration.Seconds()+1e-5 {
		return fmt.Errorf("%w: empty or overlong video", errInvalidVideo)
	}
	// FFmpeg rounds the target down to zero for sub-half-second clips.
	const target = "#EXT-X-TARGETDURATION:"
	if i := bytes.Index(data, []byte(target+"0\n")); i >= 0 {
		data[i+len(target)] = '1'
		return os.WriteFile(filename, data, 0o600)
	}
	return nil
}
