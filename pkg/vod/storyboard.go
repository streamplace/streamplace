package vod

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"math"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/media"
)

// StoryboardPrefix is where seek-preview storyboards land in the Store:
// <prefix><cid>/storyboard.json and its sheets, <prefix><cid>/<n>.jpg.
const StoryboardPrefix = "storyboards/"

const (
	storyboardTile        = 160 // px, a tile's longer side
	storyboardGrid        = 10  // tiles per sheet row and column
	storyboardMinInterval = 2   // seconds
	storyboardMaxFrames   = 1000
	storyboardJPEGQuality = 70
)

// Storyboard describes a content blob's sprite sheets: Count frames, one every
// Interval seconds of the blob's timeline, Cols x Rows tiles per sheet.
type Storyboard struct {
	Interval int `json:"interval"`
	Width    int `json:"width"`
	Height   int `json:"height"`
	Cols     int `json:"cols"`
	Rows     int `json:"rows"`
	Count    int `json:"count"`
	Sheets   int `json:"sheets"`
}

func storyboardKey(cid string) string { return StoryboardPrefix + cid + "/storyboard.json" }

func StoryboardSheetKey(cid string, sheet int) string {
	return fmt.Sprintf("%s%s/%d.jpg", StoryboardPrefix, cid, sheet)
}

// ReadStoryboard loads the storyboard GenerateStoryboard wrote for cid; the
// error wraps blob.ErrNotFound when there is none yet.
func ReadStoryboard(ctx context.Context, store blob.Store, cid string) (*Storyboard, error) {
	data, err := readWholeBlob(ctx, store, storyboardKey(cid))
	if err != nil {
		return nil, fmt.Errorf("read storyboard: %w", err)
	}
	var sb Storyboard
	if err := json.Unmarshal(data, &sb); err != nil {
		return nil, fmt.Errorf("decode storyboard: %w", err)
	}
	return &sb, nil
}

// GenerateStoryboard renders the seek-preview sprite sheets for content blob
// cid from one keyframe per frame, then writes the storyboard that lists them.
func GenerateStoryboard(ctx context.Context, store blob.Store, cid string) error {
	ctx, span := vodTracer.Start(ctx, "vod.GenerateStoryboard")
	defer span.End()
	span.SetAttributes(attribute.String("cid", cid))
	started := time.Now()

	meta, err := readMetafile(ctx, store, cid)
	if err != nil {
		return err
	}
	video := storyboardTrack(meta)
	if video == nil {
		return fmt.Errorf("no video segments to storyboard")
	}
	starts := make([]uint64, len(video.Segments))
	var total uint64
	for i, seg := range video.Segments {
		starts[i] = total
		total += seg.DurationTicks
	}
	if video.Timescale == 0 || total == 0 {
		return fmt.Errorf("video track has no duration")
	}
	duration := float64(total) / float64(video.Timescale)
	interval := max(storyboardMinInterval, int(math.Ceil(duration/storyboardMaxFrames)))
	count := max(1, int(math.Ceil(duration/float64(interval))))
	// picks[k] is the segment whose keyframe stands in for time k*interval.
	picks := make([]int, count)
	seg := 0
	for k := range picks {
		at := uint64(k*interval) * uint64(video.Timescale)
		for seg+1 < len(starts) && starts[seg+1] <= at {
			seg++
		}
		picks[k] = seg
	}

	init := commonInit(video)
	for k, pick := range picks {
		picks[k] = nearestWithInit(video, pick, init)
	}
	initSeg, err := readWholeBlob(ctx, store, BlobsPrefix+init+".mp4")
	if err != nil {
		return fmt.Errorf("read init blob: %w", err)
	}
	content, err := store.Open(ctx, BlobsPrefix+video.BlobCID+".mp4")
	if err != nil {
		return fmt.Errorf("open content blob: %w", err)
	}
	defer content.Close()
	pr, pw := io.Pipe()
	defer pr.Close()
	go func() {
		pw.CloseWithError(writeKeyframes(pw, initSeg, content, meta.FlatHeaderSize, video.Segments, picks))
	}()

	sb := Storyboard{Interval: interval, Cols: storyboardGrid, Rows: storyboardGrid, Count: count}
	sb.Width, sb.Height = storyboardTileSize(video.Width, video.Height)
	perSheet := sb.Cols * sb.Rows
	sheet := image.NewRGBA(image.Rect(0, 0, sb.Cols*sb.Width, sb.Rows*sb.Height))
	rowBytes := sb.Width * 4
	k := 0
	err = media.DecodeFrames(ctx, pr, sb.Width, sb.Height, func(rgba []byte) error {
		if k >= count {
			return fmt.Errorf("decoded more frames than the %d keyframes sent", count)
		}
		// A keyframe spanning several intervals fills each of their tiles.
		for shown := picks[k]; k < count && picks[k] == shown; k++ {
			local := k % perSheet
			x, y := (local%sb.Cols)*sb.Width, (local/sb.Cols)*sb.Height
			for row := range sb.Height {
				copy(sheet.Pix[(y+row)*sheet.Stride+x*4:], rgba[row*rowBytes:(row+1)*rowBytes])
			}
			if local == perSheet-1 || k == count-1 {
				if err := writeSheet(ctx, store, StoryboardSheetKey(cid, sb.Sheets), sheet); err != nil {
					return err
				}
				sb.Sheets++
				clear(sheet.Pix)
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("decode storyboard frames: %w", err)
	}
	if k != count {
		return fmt.Errorf("decoded frames for %d of %d storyboard tiles", k, count)
	}
	body, err := json.Marshal(sb)
	if err != nil {
		return err
	}
	if err := putBlob(ctx, store, storyboardKey(cid), "application/json", body); err != nil {
		return err
	}
	log.Log(ctx, "wrote VOD storyboard", "cid", cid, "frames", count, "sheets", sb.Sheets,
		"interval", interval, "ms", time.Since(started).Milliseconds())
	return nil
}

// StoryboardCID is the blob a video's storyboard is generated from and keyed
// by; "" for a video without a video track.
func StoryboardCID(meta *Metafile) string {
	if t := storyboardTrack(meta); t != nil {
		return t.BlobCID
	}
	return ""
}

// storyboardTrack picks the cheapest video track to decode: H.264 over other
// codecs, then the smallest.
func storyboardTrack(meta *Metafile) *MetafileTrack {
	cost := func(t *MetafileTrack) uint64 {
		c := uint64(t.Width) * uint64(t.Height)
		if !strings.HasPrefix(t.Codec, "avc1") {
			c += 1 << 40
		}
		return c
	}
	var best *MetafileTrack
	for id := range meta.Tracks {
		t := meta.Tracks[id]
		if t.Type == "video" && len(t.Segments) > 0 && (best == nil || cost(&t) < cost(best)) {
			best = &t
		}
	}
	return best
}

// storyboardTileSize fits the video's aspect ratio in a storyboardTile square,
// with even sides for the decoder's scaler.
func storyboardTileSize(width, height uint32) (int, int) {
	if width == 0 || height == 0 {
		return storyboardTile, storyboardTile * 9 / 16
	}
	scaled := func(side, longer uint32) int {
		return max(2, int(math.Round(float64(storyboardTile)*float64(side)/float64(longer)/2))*2)
	}
	if width >= height {
		return storyboardTile, scaled(height, width)
	}
	return scaled(width, height), storyboardTile
}

// commonInit is the init blob most of a track's segments decode with.
func commonInit(t *MetafileTrack) string {
	counts, best := map[string]int{}, t.InitCID
	for _, seg := range t.Segments {
		init := t.Init(seg)
		if counts[init]++; counts[init] > counts[best] {
			best = init
		}
	}
	return best
}

// nearestWithInit is the last segment up to i that decodes with init, or else
// the first one after it. One decoder makes the whole storyboard.
func nearestWithInit(t *MetafileTrack, i int, init string) int {
	for j := i; j >= 0; j-- {
		if t.Init(t.Segments[j]) == init {
			return j
		}
	}
	for i < len(t.Segments)-1 && t.Init(t.Segments[i]) != init {
		i++
	}
	return i
}

// writeKeyframes writes a video-only fMP4 to w: the track's init, then the
// first sample of each picked segment, once per segment.
func writeKeyframes(w io.Writer, initSeg []byte, content io.ReaderAt, flatHeaderSize int64, segments []MetafileSegment, picks []int) error {
	if _, err := w.Write(initSeg); err != nil {
		return err
	}
	var buf []byte
	prev := -1
	for _, i := range picks {
		if i == prev {
			continue
		}
		prev = i
		seg := segments[i]
		if int64(cap(buf)) < seg.Size {
			buf = make([]byte, seg.Size)
		}
		buf = buf[:seg.Size]
		if n, err := content.ReadAt(buf, flatHeaderSize+seg.Offset); n < len(buf) {
			return fmt.Errorf("read segment %d: %w", i, err)
		}
		key, _, err := SplitFirstSample(buf)
		if err != nil {
			return fmt.Errorf("split segment %d: %w", i, err)
		}
		if _, err := w.Write(key); err != nil {
			return err
		}
	}
	return nil
}

func writeSheet(ctx context.Context, store blob.Store, key string, sheet *image.RGBA) error {
	var out bytes.Buffer
	if err := jpeg.Encode(&out, sheet, &jpeg.Options{Quality: storyboardJPEGQuality}); err != nil {
		return fmt.Errorf("encode storyboard sheet: %w", err)
	}
	return putBlob(ctx, store, key, "image/jpeg", out.Bytes())
}

func putBlob(ctx context.Context, store blob.Store, key, contentType string, data []byte) error {
	w, err := store.NewWriter(ctx, key, contentType)
	if err != nil {
		return fmt.Errorf("open %s: %w", key, err)
	}
	defer w.Close()
	if _, err := w.Write(data); err != nil {
		return fmt.Errorf("write %s: %w", key, err)
	}
	if err := w.Complete(); err != nil {
		return fmt.Errorf("complete %s: %w", key, err)
	}
	return nil
}
