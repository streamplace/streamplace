package media

import (
	"context"
	"fmt"
	"io"

	"github.com/go-gst/go-gst/pkg/gst"
	app "github.com/go-gst/go-gst/pkg/gstapp"
)

// DecodeFrames decodes every frame of the video-only MP4 read from r, scaled
// to width x height, and hands each one to frame in order as packed RGBA.
// The slice is only valid during the call.
func DecodeFrames(ctx context.Context, r io.Reader, width, height int, frame func(rgba []byte) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	launched, err := gst.ParseLaunch(fmt.Sprintf(
		"appsrc name=src ! decodebin ! videoconvert ! videoscale ! capsfilter caps=video/x-raw,format=RGBA,width=%d,height=%d,pixel-aspect-ratio=1/1 ! appsink sync=false name=sink",
		width, height))
	if err != nil {
		return fmt.Errorf("create decode pipeline: %w", err)
	}
	pipeline, ok := launched.(gst.Pipeline)
	if !ok {
		return fmt.Errorf("create decode pipeline: parsed description is not a pipeline")
	}
	defer pipeline.SetState(gst.StateNull)

	pipeline.GetByName("src").(app.AppSrc).SetCallbacks(&app.AppSrcCallbacks{
		NeedData: ReaderNeedDataIncremental(ctx, r),
	})

	size := width * height * 4
	// Sent from gstreamer's streaming thread; read once the bus reports the failure.
	frameErr := make(chan error, 1)
	fail := func(err error) gst.FlowReturn {
		select {
		case frameErr <- err:
		default:
		}
		return gst.FlowError
	}
	pipeline.GetByName("sink").(app.AppSink).SetCallbacks(&app.AppSinkCallbacks{
		NewSample: func(sink app.AppSink) gst.FlowReturn {
			sample := sink.PullSample()
			if sample == nil {
				return gst.FlowOK
			}
			info, ok := sample.GetBuffer().Map(gst.MapRead)
			if !ok {
				return fail(fmt.Errorf("map decoded frame"))
			}
			defer info.Unmap()
			data := info.Data()
			if len(data) != size {
				return fail(fmt.Errorf("decoded frame is %d bytes, want %d", len(data), size))
			}
			if err := frame(data); err != nil {
				return fail(err)
			}
			return gst.FlowOK
		},
	})

	if pipeline.SetState(gst.StatePlaying) == gst.StateChangeFailure {
		return fmt.Errorf("decode pipeline: set playing: state change failed")
	}
	err = HandleBusMessages(ctx, pipeline)
	select {
	case ferr := <-frameErr:
		return ferr
	default:
	}
	if err != nil {
		return fmt.Errorf("decode pipeline: %w", err)
	}
	return nil
}
