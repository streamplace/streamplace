package statedb

import (
	"context"
	"encoding/json"
	"fmt"

	"stream.place/streamplace/pkg/log"
)

var TaskVODStoryboard = "vod_storyboard"

// VODStoryboardTask asks for the seek-preview storyboard of one content blob.
type VODStoryboardTask struct {
	BlobCID string `json:"blobCid"`
}

// StoryboardGenerator renders a content blob's storyboard. Installed at
// bootstrap, like VODProcessor, so pkg/statedb doesn't import pkg/vod.
type StoryboardGenerator func(ctx context.Context, blobCID string) error

func (state *StatefulDB) SetStoryboardGenerator(f StoryboardGenerator) {
	state.storyboardGenerator = f
}

// EnqueueVODStoryboard schedules a blob's storyboard; the task key makes
// repeat calls for the same blob no-ops. It yields to uploads in the VOD pool.
func (state *StatefulDB) EnqueueVODStoryboard(ctx context.Context, blobCID string) error {
	_, err := state.EnqueueTask(ctx, TaskVODStoryboard, VODStoryboardTask{BlobCID: blobCID},
		WithTaskKey("vod_storyboard:"+blobCID), WithPriority(-1))
	return err
}

// enqueueStoryboardFor schedules a freshly processed VOD's storyboard; a VOD
// without one still plays, and a request for it schedules it again.
func (state *StatefulDB) enqueueStoryboardFor(ctx context.Context, blobCID string) {
	if err := state.EnqueueVODStoryboard(ctx, blobCID); err != nil {
		log.Warn(ctx, "failed to enqueue VOD storyboard", "cid", blobCID, "error", err)
	}
}

func (state *StatefulDB) processVODStoryboardTask(ctx context.Context, task *AppTask) error {
	var t VODStoryboardTask
	if err := json.Unmarshal(task.Payload, &t); err != nil {
		return err
	}
	ctx = log.WithLogValues(ctx, "func", "processVODStoryboardTask", "cid", t.BlobCID)
	if state.storyboardGenerator == nil {
		log.Warn(ctx, "no storyboard generator configured; dropping task")
		return state.CompleteTask(ctx, task.ID)
	}
	if err := state.storyboardGenerator(ctx, t.BlobCID); err != nil {
		// Back to pending for another try, until max_tries marks it failed.
		if ferr := state.FailTask(ctx, task.ID, err.Error()); ferr != nil {
			log.Warn(ctx, "failed to release storyboard task", "error", ferr)
		}
		return fmt.Errorf("generate storyboard for %s: %w", t.BlobCID, err)
	}
	return state.CompleteTask(ctx, task.ID)
}
