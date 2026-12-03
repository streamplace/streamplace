package statedb

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

// A failed storyboard goes back to the queue for another try instead of
// staying locked, and a later enqueue for the same blob is the same task.
func TestVODStoryboardTaskRetries(t *testing.T) {
	WithAllDatabases(t, func(state *StatefulDB) {
		ctx := context.Background()
		calls := 0
		state.SetStoryboardGenerator(func(ctx context.Context, cid string) error {
			calls++
			if calls == 1 {
				return errors.New("transient")
			}
			return nil
		})
		require.NoError(t, state.EnqueueVODStoryboard(ctx, "bafyblob"))
		require.NoError(t, state.EnqueueVODStoryboard(ctx, "bafyblob"))
		run := func() *AppTask {
			task, err := state.DequeueTask(ctx, "test", TaskVODStoryboard)
			require.NoError(t, err)
			require.NotNil(t, task)
			_ = state.processTask(ctx, task)
			done, err := state.GetTask(ctx, task.ID)
			require.NoError(t, err)
			return done
		}
		require.Equal(t, TaskStatusPending, run().Status)
		require.Equal(t, TaskStatusCompleted, run().Status)
		require.Equal(t, 2, calls)
	})
}
