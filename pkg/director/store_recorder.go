package director

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/s3"
)

// storeRecorder implements liveRecorder over any blob.Store (e.g. local FileStore),
// recording bare canonical MUXL batches into live-rec/<did>/ and indexing them in statedb.
type storeRecorder struct {
	store     blob.Store
	userDID   string
	keyPrefix string
	recorder  s3.Recorder

	segCh     chan storeRecCmd
	done      chan error
	closeOnce sync.Once
	closeErr  error
	closed    atomic.Bool
	closing   sync.RWMutex
}

type storeRecCmd struct {
	seg           []byte
	start         time.Time
	livestreamURI string
	cutover       bool
	ack           chan error
}

type activeStoreUpload struct {
	key           string
	recordID      string
	livestreamURI string
	writer        blob.Writer
	totalSize     int64
	segments      []s3.RecordedSegment
}

func newStoreRecorder(store blob.Store, userDID, keyPrefix string, recorder s3.Recorder) *storeRecorder {
	r := &storeRecorder{
		store:     store,
		userDID:   userDID,
		keyPrefix: keyPrefix,
		recorder:  recorder,
		segCh:     make(chan storeRecCmd, 32),
		done:      make(chan error, 1),
	}
	go r.loop(context.Background())
	return r
}

func (r *storeRecorder) AddSegment(ctx context.Context, data []byte, start time.Time, livestreamURI string) error {
	r.closing.RLock()
	defer r.closing.RUnlock()
	if r.closed.Load() {
		return fmt.Errorf("store recorder closed")
	}
	seg := append([]byte(nil), data...)
	select {
	case r.segCh <- storeRecCmd{seg: seg, start: start, livestreamURI: livestreamURI}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *storeRecorder) Cutover(ctx context.Context) error {
	r.closing.RLock()
	if r.closed.Load() {
		r.closing.RUnlock()
		return nil
	}
	ack := make(chan error, 1)
	select {
	case r.segCh <- storeRecCmd{cutover: true, ack: ack}:
		r.closing.RUnlock()
	case <-ctx.Done():
		r.closing.RUnlock()
		return ctx.Err()
	}
	select {
	case err := <-ack:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *storeRecorder) Close(ctx context.Context) error {
	r.closeOnce.Do(func() {
		r.closing.Lock()
		r.closed.Store(true)
		close(r.segCh)
		r.closing.Unlock()
		if err := <-r.done; err != nil {
			r.closeErr = err
		}
	})
	return r.closeErr
}

type pendingStoreComplete struct {
	key       string
	recordID  string
	totalSize int64
	segments  []s3.RecordedSegment
}

func (r *storeRecorder) loop(ctx context.Context) {
	ctx = log.WithLogValues(ctx, "func", "director.storeRecorder")
	var current *activeStoreUpload
	var pendingCompletes []pendingStoreComplete
	objSeq := 0

	abortCurrent := func() {
		if current == nil {
			return
		}
		_ = current.writer.Abort()
		if r.recorder != nil && current.recordID != "" {
			_ = r.recorder.RecordAbort(ctx, current.recordID)
		}
		current = nil
	}

	flushPendingCompletes := func() error {
		if r.recorder == nil || len(pendingCompletes) == 0 {
			return nil
		}
		var firstErr error
		remaining := pendingCompletes[:0]
		for _, p := range pendingCompletes {
			if err := r.recorder.RecordComplete(ctx, p.recordID, 1, p.totalSize, p.segments); err != nil {
				log.Error(ctx, "storeRecorder: RecordComplete retry failed", "key", p.key, "error", err)
				if firstErr == nil {
					firstErr = err
				}
				remaining = append(remaining, p)
			}
		}
		pendingCompletes = remaining
		return firstErr
	}

	completeCurrent := func() error {
		pendingErr := flushPendingCompletes()
		if current == nil {
			return pendingErr
		}
		if len(current.segments) == 0 {
			abortCurrent()
			return pendingErr
		}
		if err := current.writer.Complete(); err != nil {
			abortCurrent()
			return err
		}
		done := current
		current = nil
		if r.recorder != nil && done.recordID != "" {
			if err := r.recorder.RecordComplete(ctx, done.recordID, 1, done.totalSize, done.segments); err != nil {
				log.Error(ctx, "storeRecorder: RecordComplete failed; retaining for retry", "key", done.key, "error", err)
				pendingCompletes = append(pendingCompletes, pendingStoreComplete{
					key:       done.key,
					recordID:  done.recordID,
					totalSize: done.totalSize,
					segments:  done.segments,
				})
				if pendingErr == nil {
					return err
				}
			}
		}
		return pendingErr
	}

	startCurrent := func(firstSegment time.Time, uri string) error {
		objSeq++
		now := time.Now()
		key := fmt.Sprintf("%s%s-%d.m4s", r.keyPrefix, now.UTC().Format("2006-01-02T15-04-05"), objSeq)
		w, err := r.store.NewWriter(ctx, key, "video/iso.segment")
		if err != nil {
			return err
		}
		var recID string
		if r.recorder != nil {
			id, rerr := r.recorder.RecordStart(ctx, r.userDID, "local", key, uri, firstSegment)
			if rerr != nil {
				log.Error(ctx, "storeRecorder: RecordStart failed; aborting writer", "key", key, "error", rerr)
				_ = w.Abort()
				return rerr
			}
			recID = id
		}
		current = &activeStoreUpload{
			key:           key,
			recordID:      recID,
			livestreamURI: uri,
			writer:        w,
		}
		return nil
	}

	for cmd := range r.segCh {
		if cmd.cutover {
			err := completeCurrent()
			if err != nil {
				log.Error(ctx, "storeRecorder: cutover failed", "error", err)
			}
			if cmd.ack != nil {
				cmd.ack <- err
			}
			continue
		}
		_ = flushPendingCompletes()
		if current != nil && current.livestreamURI != cmd.livestreamURI {
			if err := completeCurrent(); err != nil {
				log.Error(ctx, "storeRecorder: rollover failed", "error", err)
			}
		}
		if current == nil {
			if err := startCurrent(cmd.start, cmd.livestreamURI); err != nil {
				log.Error(ctx, "storeRecorder: start failed", "error", err)
				continue
			}
		}
		n, err := current.writer.Write(cmd.seg)
		if err != nil {
			log.Error(ctx, "storeRecorder: write failed", "key", current.key, "error", err)
			abortCurrent()
			continue
		}
		current.totalSize += int64(n)
		current.segments = append(current.segments, s3.RecordedSegment{
			StartMs: cmd.start.UnixMilli(),
			Size:    int64(len(cmd.seg)),
		})
	}
	r.done <- completeCurrent()
}
