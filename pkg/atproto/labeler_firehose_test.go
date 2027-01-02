package atproto

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	indigoatproto "github.com/bluesky-social/indigo/api/atproto"
	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/labeling"
	"github.com/bluesky-social/indigo/atproto/syntax"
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
	createLabelErr   error
	afterCreateLabel func()
	cursorErr        error
}

func (m *labelerTestModel) CreateLabel(label *model.Label) error {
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

	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{
		DID:    syntax.DID(testLabelerDID),
		Handle: syntax.Handle("labeler.test"),
		Services: map[string]identity.ServiceEndpoint{
			"atproto_labeler": {Type: "AtprotoLabeler", URL: srv.URL},
		},
		Keys: map[string]identity.VerificationMethod{
			"atproto_label": {Type: "Multikey", PublicKeyMultibase: pub.Multibase()},
		},
	})
	atsync.PLCDirectory, atsync.CachedPLCDirectory = dir, dir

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
