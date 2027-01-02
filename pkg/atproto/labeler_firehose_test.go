package atproto

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	indigoatproto "github.com/bluesky-social/indigo/api/atproto"
	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/labeling"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/bluesky-social/indigo/events"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/model"
)

const (
	testLabelerDID     = "did:plc:aaaaaaaaaaaaaaaaaaaaaaaa"
	testLabelTargetDID = "did:plc:bbbbbbbbbbbbbbbbbbbbbbbb"
)

func labelerTestKey(t *testing.T) (atcrypto.PrivateKey, atcrypto.PublicKey) {
	t.Helper()
	priv, err := atcrypto.GeneratePrivateKeyP256()
	require.NoError(t, err)
	pub, err := priv.PublicKey()
	require.NoError(t, err)
	return priv, pub
}

func signedLabelerTestLabel(t *testing.T, priv atcrypto.PrivateKey, val string) *indigoatproto.LabelDefs_Label {
	t.Helper()
	label := labeling.Label{
		Version:   labeling.ATPROTO_LABEL_VERSION,
		CreatedAt: "2024-10-23T17:51:19.128Z",
		SourceDID: testLabelerDID,
		URI:       testLabelTargetDID,
		Val:       val,
	}
	require.NoError(t, label.Sign(priv))
	lex := label.ToLexicon()
	return &lex
}

func labelerTestFrame(t *testing.T, evt *indigoatproto.LabelSubscribeLabels_Labels) []byte {
	t.Helper()
	var buf bytes.Buffer
	header := events.EventHeader{Op: events.EvtKindMessage, MsgType: "#labels"}
	require.NoError(t, header.MarshalCBOR(&buf))
	require.NoError(t, evt.MarshalCBOR(&buf))
	return buf.Bytes()
}

func useLabelerTestIdentity(atsync *ATProtoSynchronizer, pub atcrypto.PublicKey, serverURL string) {
	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{
		DID:    syntax.DID(testLabelerDID),
		Handle: syntax.Handle("labeler.test"),
		Services: map[string]identity.ServiceEndpoint{
			"atproto_labeler": {Type: "AtprotoLabeler", URL: serverURL},
		},
		Keys: map[string]identity.VerificationMethod{
			"atproto_label": {Type: "Multikey", PublicKeyMultibase: pub.Multibase()},
		},
	})
	atsync.PLCDirectory, atsync.CachedPLCDirectory = dir, dir
}

func TestHandleLabelEventSkipsNullLabel(t *testing.T) {
	atsync, mod, _ := offlineSynchronizer(t)
	_, err := mod.CreateLabeler(testLabelerDID)
	require.NoError(t, err)
	priv, pub := labelerTestKey(t)
	evt := &indigoatproto.LabelSubscribeLabels_Labels{
		Seq:    42,
		Labels: []*indigoatproto.LabelDefs_Label{nil, signedLabelerTestLabel(t, priv, "after")},
	}

	require.NotPanics(t, func() {
		err = atsync.handleLabelEvent(t.Context(), testLabelerDID, pub, evt)
	})
	require.NoError(t, err)
	labels, err := mod.GetActiveLabels(testLabelTargetDID)
	require.NoError(t, err)
	require.Len(t, labels, 1)
	require.Equal(t, "after", labels[0].Val)
	labeler, err := mod.GetLabeler(testLabelerDID)
	require.NoError(t, err)
	require.Equal(t, int64(42), labeler.Cursor)
}

type labelerTestModel struct {
	model.Model
	beforeCreateLabel func(*model.Label) error
	createLabelErr    error
	afterCreateLabel  func()
	cursorErr         error
}

func (m *labelerTestModel) CreateLabel(label *model.Label) error {
	if m.beforeCreateLabel != nil {
		if err := m.beforeCreateLabel(label); err != nil {
			return err
		}
	}
	if m.createLabelErr != nil {
		return m.createLabelErr
	}
	err := m.Model.CreateLabel(label)
	if err == nil && m.afterCreateLabel != nil {
		m.afterCreateLabel()
	}
	return err
}

func (m *labelerTestModel) UpdateLabelerCursor(did string, cursor int64) error {
	if m.cursorErr != nil {
		return m.cursorErr
	}
	return m.Model.UpdateLabelerCursor(did, cursor)
}

func TestHandleLabelEventReplaysTransientFailure(t *testing.T) {
	atsync, mod, _ := offlineSynchronizer(t)
	wrapped := &labelerTestModel{Model: mod}
	atsync.Model = wrapped
	_, err := mod.CreateLabeler(testLabelerDID)
	require.NoError(t, err)
	require.NoError(t, mod.UpdateLabelerCursor(testLabelerDID, 7))
	priv, pub := labelerTestKey(t)
	evt := &indigoatproto.LabelSubscribeLabels_Labels{
		Seq:    42,
		Labels: []*indigoatproto.LabelDefs_Label{signedLabelerTestLabel(t, priv, "after")},
	}

	writeErr := errors.New("label write unavailable")
	wrapped.createLabelErr = writeErr
	err = atsync.handleLabelEvent(t.Context(), testLabelerDID, pub, evt)
	require.ErrorIs(t, err, writeErr)
	labeler, err := mod.GetLabeler(testLabelerDID)
	require.NoError(t, err)
	require.Equal(t, int64(7), labeler.Cursor, "a failed batch must remain eligible for replay")
	labels, err := mod.GetActiveLabels(testLabelTargetDID)
	require.NoError(t, err)
	require.Empty(t, labels)

	wrapped.createLabelErr = nil
	require.NoError(t, atsync.handleLabelEvent(t.Context(), testLabelerDID, pub, evt))
	labeler, err = mod.GetLabeler(testLabelerDID)
	require.NoError(t, err)
	require.Equal(t, int64(42), labeler.Cursor)
	labels, err = mod.GetActiveLabels(testLabelTargetDID)
	require.NoError(t, err)
	require.Len(t, labels, 1)

	older := &indigoatproto.LabelSubscribeLabels_Labels{
		Seq:    41,
		Labels: []*indigoatproto.LabelDefs_Label{signedLabelerTestLabel(t, priv, "older")},
	}
	require.NoError(t, atsync.handleLabelEvent(t.Context(), testLabelerDID, pub, older))
	labeler, err = mod.GetLabeler(testLabelerDID)
	require.NoError(t, err)
	require.Equal(t, int64(42), labeler.Cursor, "an older delivery must not move the cursor backwards")

	cursorErr := errors.New("cursor write unavailable")
	wrapped.cursorErr = cursorErr
	evt.Seq = 43
	err = atsync.handleLabelEvent(t.Context(), testLabelerDID, pub, evt)
	require.ErrorIs(t, err, cursorErr)
	labeler, err = mod.GetLabeler(testLabelerDID)
	require.NoError(t, err)
	require.Equal(t, int64(42), labeler.Cursor)
}

func TestHandleLabelEventCancellationDoesNotCommitCursor(t *testing.T) {
	atsync, mod, _ := offlineSynchronizer(t)
	wrapped := &labelerTestModel{Model: mod}
	atsync.Model = wrapped
	_, err := mod.CreateLabeler(testLabelerDID)
	require.NoError(t, err)
	require.NoError(t, mod.UpdateLabelerCursor(testLabelerDID, 7))
	priv, pub := labelerTestKey(t)
	evt := &indigoatproto.LabelSubscribeLabels_Labels{
		Seq:    42,
		Labels: []*indigoatproto.LabelDefs_Label{signedLabelerTestLabel(t, priv, "after")},
	}
	ctx, cancel := context.WithCancel(t.Context())
	wrapped.afterCreateLabel = cancel

	err = atsync.handleLabelEvent(ctx, testLabelerDID, pub, evt)
	require.ErrorIs(t, err, context.Canceled)
	labeler, err := mod.GetLabeler(testLabelerDID)
	require.NoError(t, err)
	require.Equal(t, int64(7), labeler.Cursor, "cancellation before the cursor write must leave the batch eligible for replay")
	labels, err := mod.GetActiveLabels(testLabelTargetDID)
	require.NoError(t, err)
	require.Len(t, labels, 1, "a completed write may be repeated safely on replay")

	evt.Seq = 43
	err = atsync.handleLabelEvent(ctx, testLabelerDID, pub, evt)
	require.ErrorIs(t, err, context.Canceled, "a queued batch must not run after stream cancellation")
	labeler, err = mod.GetLabeler(testLabelerDID)
	require.NoError(t, err)
	require.Equal(t, int64(7), labeler.Cursor)

	wrapped.afterCreateLabel = nil
	evt.Seq = 42
	require.NoError(t, atsync.handleLabelEvent(t.Context(), testLabelerDID, pub, evt))
	evt.Seq = 43
	require.NoError(t, atsync.handleLabelEvent(t.Context(), testLabelerDID, pub, evt))
	labeler, err = mod.GetLabeler(testLabelerDID)
	require.NoError(t, err)
	require.Equal(t, int64(43), labeler.Cursor)
}

func TestLabelerFirehoseCancellationStopsQueuedBatches(t *testing.T) {
	atsync, mod, _ := offlineSynchronizer(t)
	wrapped := &labelerTestModel{Model: mod}
	atsync.Model = wrapped
	_, err := mod.CreateLabeler(testLabelerDID)
	require.NoError(t, err)
	require.NoError(t, mod.UpdateLabelerCursor(testLabelerDID, 7))
	priv, pub := labelerTestKey(t)
	frames := [][]byte{
		labelerTestFrame(t, &indigoatproto.LabelSubscribeLabels_Labels{
			Seq:    42,
			Labels: []*indigoatproto.LabelDefs_Label{signedLabelerTestLabel(t, priv, "first")},
		}),
		labelerTestFrame(t, &indigoatproto.LabelSubscribeLabels_Labels{
			Seq:    43,
			Labels: []*indigoatproto.LabelDefs_Label{signedLabelerTestLabel(t, priv, "second")},
		}),
	}

	firstWriteStarted := make(chan struct{})
	releaseFirstWrite := make(chan struct{})
	secondBatchQueued := make(chan struct{})
	var writes []string
	writeErr := errors.New("label write unavailable")
	wrapped.beforeCreateLabel = func(label *model.Label) error {
		writes = append(writes, label.Val)
		if len(writes) == 1 {
			close(firstWriteStarted)
			<-releaseFirstWrite
			return writeErr
		}
		return nil
	}

	serverErr := make(chan error, 2)
	cursors := make(chan string, 2)
	var connections atomic.Int32
	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		con, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			serverErr <- err
			return
		}
		defer con.Close()
		cursors <- r.URL.Query().Get("cursor")
		if connections.Add(1) == 2 {
			for _, frame := range frames {
				if err := con.WriteMessage(websocket.BinaryMessage, frame); err != nil {
					serverErr <- err
					return
				}
			}
			return
		}
		if err := con.WriteMessage(websocket.BinaryMessage, frames[0]); err != nil {
			serverErr <- err
			return
		}
		select {
		case <-firstWriteStarted:
		case <-time.After(5 * time.Second):
			serverErr <- errors.New("timed out waiting for the first label write")
			return
		}
		if err := con.WriteMessage(websocket.BinaryMessage, frames[1]); err != nil {
			serverErr <- err
			return
		}
		pongReceived := make(chan struct{})
		con.SetPongHandler(func(string) error {
			close(pongReceived)
			return nil
		})
		readDone := make(chan error, 1)
		go func() {
			_, _, err := con.NextReader()
			readDone <- err
		}()
		// The pong arrives only after the client has read and queued frame two.
		if err := con.WriteControl(websocket.PingMessage, nil, time.Now().Add(time.Second)); err != nil {
			serverErr <- err
			return
		}
		select {
		case <-pongReceived:
		case err := <-readDone:
			serverErr <- fmt.Errorf("websocket queue barrier: %w", err)
			return
		case <-time.After(5 * time.Second):
			serverErr <- errors.New("timed out waiting for the websocket queue barrier")
			return
		}
		close(secondBatchQueued)
		select {
		case err := <-readDone:
			if err == nil {
				serverErr <- errors.New("labeler stream sent an unexpected data frame")
			}
		case <-time.After(5 * time.Second):
			serverErr <- errors.New("timed out waiting for the labeler to disconnect")
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	defer func() {
		select {
		case <-releaseFirstWrite:
		default:
			close(releaseFirstWrite)
		}
	}()
	useLabelerTestIdentity(atsync, pub, srv.URL)

	startRetry := func() <-chan error {
		done := make(chan error, 1)
		go func() {
			done <- atsync.StartLabelerFirehoseRetry(ctx, testLabelerDID)
		}()
		return done
	}
	waitRetry := func(done <-chan error) error {
		t.Helper()
		select {
		case err := <-done:
			return err
		case err := <-serverErr:
			t.Fatalf("labeler server failed: %v", err)
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for the labeler stream")
		}
		return nil
	}
	nextCursor := func() string {
		t.Helper()
		select {
		case cursor := <-cursors:
			return cursor
		case err := <-serverErr:
			t.Fatalf("labeler server failed: %v", err)
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for the labeler cursor")
		}
		return ""
	}

	done := startRetry()
	select {
	case <-secondBatchQueued:
	case err := <-serverErr:
		t.Fatalf("labeler server failed: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the second batch to queue")
	}
	close(releaseFirstWrite)
	require.Error(t, waitRetry(done))
	require.Equal(t, "7", nextCursor())
	require.Equal(t, []string{"first"}, writes, "the queued batch must not attempt a write")
	labeler, err := mod.GetLabeler(testLabelerDID)
	require.NoError(t, err)
	require.Equal(t, int64(7), labeler.Cursor)
	labels, err := mod.GetActiveLabels(testLabelTargetDID)
	require.NoError(t, err)
	require.Empty(t, labels)

	// Reconnect from the saved cursor and replay both batches successfully.
	done = startRetry()
	require.Error(t, waitRetry(done))
	require.Equal(t, "7", nextCursor())
	require.Equal(t, []string{"first", "first", "second"}, writes)
	labeler, err = mod.GetLabeler(testLabelerDID)
	require.NoError(t, err)
	require.Equal(t, int64(43), labeler.Cursor)
	labels, err = mod.GetActiveLabels(testLabelTargetDID)
	require.NoError(t, err)
	require.Len(t, labels, 2)
	require.ElementsMatch(t, []string{"first", "second"}, []string{labels[0].Val, labels[1].Val})
	select {
	case err := <-serverErr:
		t.Fatalf("labeler server failed: %v", err)
	default:
	}
}

func TestLabelerFirehoseReconnectBackoff(t *testing.T) {
	atsync, _, _ := offlineSynchronizer(t)
	_, pub := labelerTestKey(t)
	connections := make(chan time.Time, 16)
	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		con, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		connections <- time.Now()
		con.Close()
	}))
	defer srv.Close()

	useLabelerTestIdentity(atsync, pub, srv.URL)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- atsync.StartLabelerFirehose(ctx, testLabelerDID)
	}()
	nextConnection := func() time.Time {
		t.Helper()
		select {
		case connected := <-connections:
			return connected
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for a labeler connection")
			return time.Time{}
		}
	}
	first := nextConnection()
	second := nextConnection()
	require.GreaterOrEqual(t, second.Sub(first), 900*time.Millisecond, "post-dial reconnects must back off")

	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("cancellation did not interrupt reconnect backoff")
	}
}
