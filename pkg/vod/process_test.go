package vod

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/gstinit"
	"stream.place/streamplace/pkg/muxl"
)

func getFixture(name string) string {
	_, filename, _, _ := runtime.Caller(0)
	dir := filepath.Dir(filename)
	return filepath.Join(dir, "..", "..", "test", "fixtures", name)
}

// gstWarmup ensures gstreamer is initialized once per test process. The
// VOD-pipeline tests skip the leak-tracing wrapper (see comment in
// pkg/media/vod_pipeline_test.go).
var gstWarmup sync.Once

func warmGST() { gstWarmup.Do(gstinit.InitGST) }

func TestStreamThroughMuxlStorageError(t *testing.T) {
	warmGST()
	fixture, err := os.ReadFile(getFixture("av1-12-aac.mp4"))
	require.NoError(t, err)
	signer, err := newUploadSigner(time.Now())
	require.NoError(t, err)
	storageErr := errors.New("staging storage unavailable")
	done := make(chan error, 1)
	go func() {
		_, err := streamThroughMuxl(t.Context(), bytes.NewReader(fixture), int64(len(fixture)), signer.SignerInput, func(*muxl.MuxlEvent) error { return storageErr })
		done <- err
	}()
	select {
	case err := <-done:
		require.ErrorIs(t, err, storageErr)
	case <-time.After(30 * time.Second):
		t.Fatal("signer did not shut down after storage failed")
	}
}
