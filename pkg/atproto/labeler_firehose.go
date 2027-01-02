package atproto

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	indigoatproto "github.com/bluesky-social/indigo/api/atproto"
	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/labeling"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/bluesky-social/indigo/events"
	"github.com/bluesky-social/indigo/events/schedulers/parallel"
	"github.com/bluesky-social/indigo/util"
	"github.com/gorilla/websocket"
	"golang.org/x/sync/errgroup"
	"stream.place/streamplace/pkg/aqhttp"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/spmetrics"
)

func (atsync *ATProtoSynchronizer) StartLabelerFirehose(ctx context.Context, did string) error {
	if _, err := atsync.indexingDID(ctx, did); err != nil {
		return err
	}
	// The series exists at 0 from here, so a labeler that never connects
	// shows as 0 rather than as nothing.
	spmetrics.LabelerFirehosesConnected.WithLabelValues(did)
	backoff := time.Second

	for {
		if ctx.Err() != nil {
			return nil
		}
		if _, err := atsync.indexingDID(ctx, did); err != nil {
			return err
		}
		started := time.Now()
		err := atsync.StartLabelerFirehoseRetry(ctx, did)
		if ctx.Err() != nil {
			return nil
		}
		if time.Since(started) >= time.Minute {
			backoff = time.Second
		}
		log.Warn(ctx, "labeler firehose ended; reconnecting", "err", err, "backoff", backoff)
		if err := sleepCtx(ctx, backoff); err != nil {
			return nil
		}
		backoff = min(2*backoff, 30*time.Second)
	}
}

// handleLabelEvent applies one batch before committing its cursor. A panic is
// isolated to its label; operational errors and cancellation abort for replay.
func (atsync *ATProtoSynchronizer) handleLabelEvent(ctx context.Context, did string, pub atcrypto.PublicKey, evt *indigoatproto.LabelSubscribeLabels_Labels) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := atsync.indexingDID(ctx, did); err != nil {
		return err
	}
	for _, labelLex := range evt.Labels {
		if err := ctx.Err(); err != nil {
			return err
		}
		if labelLex == nil {
			log.Warn(ctx, "skipping null label")
			continue
		}
		err := log.Recover(ctx, func() error {
			return atsync.handleLabel(ctx, did, pub, labelLex)
		})
		if err == nil {
			continue
		}
		var panicErr *log.PanicError
		if errors.As(err, &panicErr) {
			continue
		}
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := atsync.Model.UpdateLabelerCursor(did, evt.Seq); err != nil {
		return fmt.Errorf("failed to update labeler cursor: %w", err)
	}
	return nil
}

func (atsync *ATProtoSynchronizer) handleLabel(ctx context.Context, did string, pub atcrypto.PublicKey, labelLex *indigoatproto.LabelDefs_Label) error {
	l := labeling.FromLexicon(labelLex)
	if l.SourceDID != did {
		log.Warn(ctx, "label source does not match signer", "src", l.SourceDID)
		return nil
	}
	if err := l.VerifySignature(pub); err != nil {
		log.Error(ctx, "failed to verify label signature", "err", err)
		return nil
	}
	if err := l.VerifySyntax(); err != nil {
		log.Error(ctx, "failed to verify label syntax", "err", err)
		return nil
	}
	bs := bytes.Buffer{}
	if err := labelLex.MarshalCBOR(&bs); err != nil {
		log.Error(ctx, "failed to marshal label", "err", err)
		return nil
	}
	cts, err := time.Parse(util.ISO8601, l.CreatedAt)
	if err != nil {
		log.Error(ctx, "failed to parse label created time", "err", err)
		return nil
	}
	var exp time.Time
	if l.ExpiresAt != nil {
		e, err := time.Parse(util.ISO8601, *l.ExpiresAt)
		if err != nil {
			log.Error(ctx, "failed to parse label expiration time", "err", err)
			return nil
		}
		exp = e.UTC()
	} else {
		exp = time.Time{}
	}
	neg := false
	if l.Negated != nil {
		neg = *l.Negated
	}

	var targetDID string

	// the URI can either be a true URI or a DID, so
	aturi, err1 := syntax.ParseATURI(l.URI)
	if err1 != nil {
		labelDID, err2 := syntax.ParseDID(l.URI)
		if err2 != nil {
			log.Error(ctx, "failed to parse label URI as either ATURI or DID", "err1", err1, "err2", err2)
			return nil
		}
		targetDID = labelDID.String()
	} else {
		labelDID, err := aturi.Authority().AsDID()
		if err != nil {
			log.Error(ctx, "failed to parse label URI as ATURI", "err", err)
			return nil
		}
		targetDID = labelDID.String()
		// if it's a chat message, attempt to send it to the streamers' websocket
		if aturi.Collection() == "place.stream.chat.message" {
			msg, err := atsync.Model.GetChatMessage(l.URI)
			if err != nil {
				return fmt.Errorf("failed to get chat message for label: %w", err)
			}
			if msg == nil {
				log.Debug(ctx, "chat message not found for label, skipping", "uri", l.URI)
				return nil
			}
			chatView, err := msg.ToStreamplaceMessageView()
			if err != nil {
				log.Error(ctx, "failed to convert chat message to streamplace message view", "err", err)
				return nil
			}
			isTrue := true
			chatView.Deleted = &isTrue
			atsync.Bus.Publish(msg.StreamerRepoDID, chatView)
		}
	}

	log.Log(ctx, "labeler label", "targetDID", targetDID, "uri", l.URI, "cid", l.CID, "createdAt", cts, "expiresAt", exp, "negated", neg, "sourceDID", l.SourceDID, "val", l.Val, "version", l.Version)
	if err := atsync.Model.CreateLabel(&model.Label{
		Cid:     l.CID,
		Cts:     cts.UTC(),
		Exp:     exp,
		Neg:     neg,
		Sig:     l.Sig,
		Src:     l.SourceDID,
		Uri:     l.URI,
		Val:     l.Val,
		Ver:     &l.Version,
		Record:  bs.Bytes(),
		RepoDID: targetDID,
	}); err != nil {
		return fmt.Errorf("failed to create label: %w", err)
	}
	// Publish our generated label type — bus consumers (e.g. the
	// media ban watcher) type-switch on it, not on indigo's.
	busLabel := &comatproto.LabelDefs_Label{}
	if err := busLabel.UnmarshalCBOR(bytes.NewReader(bs.Bytes())); err != nil {
		log.Error(ctx, "failed to decode label for bus publish", "err", err)
		return nil
	}
	atsync.Bus.Publish(targetDID, busLabel)
	return nil
}

func (atsync *ATProtoSynchronizer) StartLabelerFirehoseRetry(ctx context.Context, did string) error {
	if _, err := atsync.indexingDID(ctx, did); err != nil {
		return err
	}
	ctx = log.WithLogValues(ctx, "func", "StartLabelerFirehose")

	ident, err := atsync.resolveIdent(ctx, did, true)
	if err != nil {
		return fmt.Errorf("failed to resolve DID %s: %w", did, err)
	}

	ctx = log.WithLogValues(ctx, "labelerDID", ident.DID.String(), "labelerHandle", ident.Handle.String())

	pub, err := ident.GetPublicKey("atproto_label")
	if err != nil {
		return fmt.Errorf("failed to get public key for labeler %s: %w", did, err)
	}

	labeler, ok := ident.Services["atproto_labeler"]
	if !ok {
		return fmt.Errorf("labeler %s does not have a atproto_labeler service", did)
	}

	ctx = log.WithLogValues(ctx, "func", "StartFirehose")
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	dialer := websocket.DefaultDialer
	u, err := url.Parse(labeler.URL)
	if err != nil {
		return fmt.Errorf("invalid labeler URI: %w", err)
	}
	u.Path = "xrpc/com.atproto.label.subscribeLabels"
	if u.Scheme == "http" {
		u.Scheme = "ws"
	} else if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		return fmt.Errorf("invalid labeler URI scheme: %s", labeler.URL)
	}
	dbLabeler, err := atsync.Model.GetLabeler(did)
	if err != nil {
		return fmt.Errorf("failed to get labeler %s: %w", did, err)
	}
	if dbLabeler == nil {
		dbLabeler, err = atsync.Model.CreateLabeler(did)
		if err != nil {
			return fmt.Errorf("failed to create labeler %s: %w", did, err)
		}
	}
	query := u.Query()
	query.Set("cursor", fmt.Sprintf("%d", dbLabeler.Cursor))
	u.RawQuery = query.Encode()

	con, _, err := dialer.Dial(u.String(), http.Header{
		"User-Agent": []string{aqhttp.UserAgent},
	})
	if err != nil {
		return fmt.Errorf("subscribing to firehose failed (dialing): %w", err)
	}
	spmetrics.LabelerFirehosesConnected.WithLabelValues(did).Inc()
	defer spmetrics.LabelerFirehosesConnected.WithLabelValues(did).Dec()
	rsc := &events.RepoStreamCallbacks{
		LabelLabels: func(evt *indigoatproto.LabelSubscribeLabels_Labels) error {
			err := log.Recover(ctx, func() error {
				return atsync.handleLabelEvent(ctx, did, pub, evt)
			})
			if err != nil {
				cancel()
			}
			return err
		},
		LabelInfo: func(evt *indigoatproto.LabelSubscribeLabels_Info) error {
			log.Log(ctx, "labeler info", "name", evt.Name, "message", evt.Message)
			return nil
		},
		Error: func(evt *events.ErrorFrame) error {
			log.Error(ctx, "firehose error", "err", evt.Error, "message", evt.Message)
			cancel()
			return fmt.Errorf("firehose error: %s", evt.Error)
		},
	}

	scheduler := parallel.NewScheduler(
		10,
		100,
		did,
		recoverEvents(ctx, rsc.EventHandler),
	)

	log.Log(ctx, "starting labeler firehose consumer", "labelerDID", did)

	g, ctx := errgroup.WithContext(ctx)

	g.Go(func() error {
		return events.HandleRepoStream(ctx, con, scheduler, nil)
	})

	return g.Wait()
}
