package media

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/gif"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/go-gst/go-gst/pkg/gst"
	app "github.com/go-gst/go-gst/pkg/gstapp"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/gstinit"
)

func TestLinkedVideoCodecs(t *testing.T) {
	gstinit.InitGST()

	cases := []struct {
		name     string
		pipeline string
	}{
		{
			name:     "H264",
			pipeline: "videotestsrc num-buffers=15 ! video/x-raw,format=I420,width=160,height=120,framerate=30/1 ! x264enc speed-preset=ultrafast tune=zerolatency ! h264parse ! avdec_h264 ! appsink name=sink sync=false",
		},
		{
			name:     "HEVC",
			pipeline: "videotestsrc num-buffers=15 ! video/x-raw,format=I420,width=160,height=120,framerate=30/1 ! x265enc speed-preset=ultrafast tune=zerolatency ! h265parse ! avdec_h265 ! appsink name=sink sync=false",
		},
		{
			name:     "VP8_vpx",
			pipeline: "videotestsrc num-buffers=15 ! video/x-raw,format=I420,width=160,height=120,framerate=30/1 ! vp8enc deadline=1 ! vp8dec ! appsink name=sink sync=false",
		},
		{
			name:     "VP8_libav",
			pipeline: "videotestsrc num-buffers=15 ! video/x-raw,format=I420,width=160,height=120,framerate=30/1 ! vp8enc deadline=1 ! avdec_vp8 ! appsink name=sink sync=false",
		},
		{
			name:     "VP9_vpx",
			pipeline: "videotestsrc num-buffers=15 ! video/x-raw,format=I420,width=160,height=120,framerate=30/1 ! vp9enc deadline=1 ! vp9parse ! vp9dec ! appsink name=sink sync=false",
		},
		{
			name:     "VP9_libav",
			pipeline: "videotestsrc num-buffers=15 ! video/x-raw,format=I420,width=160,height=120,framerate=30/1 ! vp9enc deadline=1 ! vp9parse ! avdec_vp9 ! appsink name=sink sync=false",
		},
		{
			name:     "AV1",
			pipeline: "videotestsrc num-buffers=15 ! video/x-raw,format=I420,width=160,height=120,framerate=30/1 ! svtav1enc preset=12 ! av1parse ! avdec_libdav1d ! appsink name=sink sync=false",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			launched, err := gst.ParseLaunch(tc.pipeline)
			require.NoError(t, err)
			pipeline := launched.(gst.Pipeline)

			var mu sync.Mutex
			var frames int
			var gotWidth, gotHeight int
			pipeline.GetByName("sink").(app.AppSink).SetCallbacks(&app.AppSinkCallbacks{
				NewSample: func(sink app.AppSink) gst.FlowReturn {
					sample := sink.PullSample()
					if sample == nil {
						return gst.FlowEOS
					}
					buf := sample.GetBuffer()
					if buf == nil || buf.GetSize() == 0 {
						return gst.FlowError
					}
					caps := sample.GetCaps()
					mu.Lock()
					frames++
					if caps != nil && caps.GetSize() > 0 {
						s := caps.GetStructure(0)
						if w, ok := s.GetInt("width"); ok {
							gotWidth = int(w)
						}
						if h, ok := s.GetInt("height"); ok {
							gotHeight = int(h)
						}
					}
					mu.Unlock()
					return gst.FlowOK
				},
			})

			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			busErr := make(chan error, 1)
			go func() { busErr <- HandleBusMessages(ctx, pipeline) }()
			require.NotEqual(t, gst.StateChangeFailure, pipeline.SetState(gst.StatePlaying))
			defer pipeline.SetState(gst.StateNull)
			require.NoError(t, <-busErr)

			mu.Lock()
			defer mu.Unlock()
			require.GreaterOrEqual(t, frames, 10, "expected decoded frames from %s", tc.name)
			require.Equal(t, 160, gotWidth)
			require.Equal(t, 120, gotHeight)
		})
	}

	require.NoError(t, SelfTest(context.Background()))
}

func TestGIFEncoder(t *testing.T) {
	gstinit.InitGST()

	launched, err := gst.ParseLaunch("videotestsrc num-buffers=5 ! video/x-raw,format=RGBA,width=160,height=120,framerate=10/1 ! appsink name=sink sync=false")
	require.NoError(t, err)
	pipeline := launched.(gst.Pipeline)

	var enc GIFEncoder
	var addErr error
	var mu sync.Mutex
	pipeline.GetByName("sink").(app.AppSink).SetCallbacks(&app.AppSinkCallbacks{
		NewSample: func(sink app.AppSink) gst.FlowReturn {
			sample := sink.PullSample()
			if sample == nil {
				return gst.FlowEOS
			}
			data, err := copyBufferData(sample.GetBuffer())
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				addErr = err
				return gst.FlowError
			}
			if err := enc.AddRGBA(data, 160, 120, 100*time.Millisecond); err != nil {
				addErr = err
				return gst.FlowError
			}
			return gst.FlowOK
		},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	busErr := make(chan error, 1)
	go func() { busErr <- HandleBusMessages(ctx, pipeline) }()
	require.NotEqual(t, gst.StateChangeFailure, pipeline.SetState(gst.StatePlaying))
	defer pipeline.SetState(gst.StateNull)
	require.NoError(t, <-busErr)
	require.NoError(t, addErr)

	var buf bytes.Buffer
	require.NoError(t, enc.Encode(&buf))

	decoded, err := gif.DecodeAll(bytes.NewReader(buf.Bytes()))
	require.NoError(t, err)
	require.Len(t, decoded.Image, 5)
	require.Equal(t, 0, decoded.LoopCount)
	require.Equal(t, 160, decoded.Config.Width)
	require.Equal(t, 120, decoded.Config.Height)
	for i, d := range decoded.Delay {
		require.Equal(t, 10, d, "frame %d delay (centiseconds)", i)
	}
	require.Greater(t, len(decoded.Image[0].Palette), 16, "smpte test pattern should quantize to multiple colors")
}

func TestGIFEncoderErrors(t *testing.T) {
	var empty GIFEncoder
	require.Error(t, empty.Encode(&bytes.Buffer{}))
	require.Error(t, empty.AddFrame(nil, time.Second))
	require.Error(t, empty.AddRGBA(make([]byte, 10), 16, 16, time.Second))
	require.Error(t, empty.AddRGBA(nil, math.MaxInt/2, 1, time.Second))
	require.Error(t, empty.AddRGBA(nil, 1<<30, 4, time.Second))

	var enc GIFEncoder
	require.NoError(t, enc.AddFrame(image.NewRGBA(image.Rect(0, 0, 16, 16)), 50*time.Millisecond))
	require.Error(t, enc.AddFrame(image.NewRGBA(image.Rect(0, 0, 32, 16)), 50*time.Millisecond))
}

func TestGIFEncoderCroppedPaletted(t *testing.T) {
	pal := color.Palette{color.Black, color.RGBA{R: 255, A: 255}}
	full := image.NewPaletted(image.Rect(0, 0, 32, 32), pal)
	full.SetColorIndex(12, 14, 1)
	crop := full.SubImage(image.Rect(10, 10, 26, 26))

	var enc GIFEncoder
	require.NoError(t, enc.AddFrame(crop, 50*time.Millisecond))
	var buf bytes.Buffer
	require.NoError(t, enc.Encode(&buf))

	decoded, err := gif.DecodeAll(bytes.NewReader(buf.Bytes()))
	require.NoError(t, err)
	require.Len(t, decoded.Image, 1)
	require.Equal(t, 16, decoded.Config.Width)
	require.Equal(t, 16, decoded.Config.Height)
	require.Equal(t, uint8(1), decoded.Image[0].ColorIndexAt(2, 4))
}
