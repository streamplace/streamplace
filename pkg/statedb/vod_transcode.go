package statedb

import (
	"context"
	"encoding/json"
	"fmt"

	"stream.place/streamplace/pkg/log"
)

var TaskVODTranscode = "vod_transcode"

// VODTranscodeTask requests station-side transcoding of a source video track
// into derived ing.dasl.muxl.track renditions using the active runtime ladder.
type VODTranscodeTask struct {
	SourceCID string `json:"sourceCid"`
	SourceURI string `json:"sourceUri,omitempty"`
	SourceDID string `json:"sourceDid,omitempty"`
}

// VODTranscoder runs a VODTranscodeTask. Installed at bootstrap so pkg/statedb
// stays free of media/transcode dependencies.
type VODTranscoder func(ctx context.Context, t VODTranscodeTask) error

func (state *StatefulDB) SetVODTranscoder(f VODTranscoder) {
	state.vodTranscoder = f
}

// EnqueueVODTranscode schedules async VOD transcoding for sourceCID; the task
// key makes repeated calls for the same source blob idempotent.
func (state *StatefulDB) EnqueueVODTranscode(ctx context.Context, sourceCID, sourceURI, sourceDID string) error {
	if sourceCID == "" {
		return nil
	}
	_, err := state.EnqueueTask(ctx, TaskVODTranscode, VODTranscodeTask{
		SourceCID: sourceCID,
		SourceURI: sourceURI,
		SourceDID: sourceDID,
	}, WithTaskKey("vod_transcode:"+sourceCID), WithPriority(-1))
	return err
}

func (state *StatefulDB) enqueueVODTranscodeFor(ctx context.Context, sourceCID, sourceDID string) {
	if state.CLI == nil || !state.CLI.TranscodeVOD || sourceCID == "" {
		return
	}
	if err := state.EnqueueVODTranscode(ctx, sourceCID, "", sourceDID); err != nil {
		log.Warn(ctx, "failed to enqueue VOD transcode", "cid", sourceCID, "error", err)
	}
}

func (state *StatefulDB) processVODTranscodeTask(ctx context.Context, task *AppTask) error {
	var t VODTranscodeTask
	if err := json.Unmarshal(task.Payload, &t); err != nil {
		return err
	}
	ctx = log.WithLogValues(ctx, "func", "processVODTranscodeTask", "cid", t.SourceCID)
	if state.vodTranscoder == nil {
		log.Warn(ctx, "no VOD transcoder configured; dropping task")
		return state.CompleteTask(ctx, task.ID)
	}
	if err := state.vodTranscoder(ctx, t); err != nil {
		if ferr := state.FailTask(ctx, task.ID, err.Error()); ferr != nil {
			log.Warn(ctx, "failed to release vod transcode task", "error", ferr)
		}
		return fmt.Errorf("transcode VOD %s: %w", t.SourceCID, err)
	}
	return state.CompleteTask(ctx, task.ID)
}
