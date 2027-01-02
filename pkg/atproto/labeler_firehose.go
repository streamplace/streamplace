package atproto

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"

	indigoatproto "github.com/bluesky-social/indigo/api/atproto"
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
	retryCount := 0
	retryWindow := time.Now()

	for {
		if ctx.Err() != nil {
			return nil
		}
		if _, err := atsync.indexingDID(ctx, did); err != nil {
			return err
		}
		err := atsync.StartLabelerFirehoseRetry(ctx, did)
		if err != nil {
			log.Error(ctx, "firehose error", "err", err)

			// Check if we're within the 1-minute window
			now := time.Now()
			if now.Sub(retryWindow) > time.Minute {
				// Reset the counter if more than a minute has passed
				retryCount = 1
				retryWindow = now
			} else {
				// Increment retry count if within the window
				retryCount++
				if retryCount >= 3 {
					log.Warn(ctx, "firehose failed 3 times within a minute, backing off", "err", err)
					time.Sleep(5 * time.Second)
					retryCount = 0
					retryWindow = time.Now()
				}
			}
		}
	}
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
			if _, err := atsync.indexingDID(ctx, did); err != nil {
				return err
			}
			err = atsync.Model.UpdateLabelerCursor(did, evt.Seq)
			if err != nil {
				log.Error(ctx, "failed to update labeler cursor", "err", err)
			}
			for _, labelLex := range evt.Labels {
				l := labeling.FromLexicon(labelLex)
				if l.SourceDID != did {
					log.Warn(ctx, "label source does not match signer", "src", l.SourceDID)
					continue
				}
				err = l.VerifySignature(pub)
				if err != nil {
					log.Error(ctx, "failed to verify label signature", "err", err)
					continue
				}
				err = l.VerifySyntax()
				if err != nil {
					log.Error(ctx, "failed to verify label syntax", "err", err)
					continue
				}
				bs := bytes.Buffer{}
				err = labelLex.MarshalCBOR(&bs)
				if err != nil {
					log.Error(ctx, "failed to marshal label", "err", err)
					continue
				}
				cts, err := time.Parse(util.ISO8601, l.CreatedAt)
				if err != nil {
					log.Error(ctx, "failed to parse label created time", "err", err)
					continue
				}
				var exp time.Time
				if l.ExpiresAt != nil {
					e, err := time.Parse(util.ISO8601, *l.ExpiresAt)
					if err != nil {
						log.Error(ctx, "failed to parse label expiration time", "err", err)
						continue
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
					did, err2 := syntax.ParseDID(l.URI)
					if err2 != nil {
						log.Error(ctx, "failed to parse label URI as either ATURI or DID", "err1", err1, "err2", err2)
						continue
					}
					targetDID = did.String()
				} else {
					did, err := aturi.Authority().AsDID()
					if err != nil {
						log.Error(ctx, "failed to parse label URI as ATURI", "err", err)
						continue
					}
					targetDID = did.String()
					// if it's a chat message, attempt to send it to the streamers' websocket
					if aturi.Collection() == "place.stream.chat.message" {
						msg, err := atsync.Model.GetChatMessage(l.URI)
						if err != nil {
							log.Error(ctx, "failed to get chat message for label", "err", err)
							continue
						}
						if msg == nil {
							log.Debug(ctx, "chat message not found for label, skipping", "uri", l.URI)
							continue
						}
						chatView, err := msg.ToStreamplaceMessageView()
						if err != nil {
							log.Error(ctx, "failed to convert chat message to streamplace message view", "err", err)
							continue
						}
						isTrue := true
						chatView.Deleted = &isTrue
						atsync.Bus.Publish(msg.StreamerRepoDID, chatView)
					}
				}

				log.Log(ctx, "labeler label", "targetDID", targetDID, "uri", l.URI, "cid", l.CID, "createdAt", cts, "expiresAt", exp, "negated", neg, "sourceDID", l.SourceDID, "val", l.Val, "version", l.Version)
				err = atsync.Model.CreateLabel(&model.Label{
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
				})
				if err != nil {
					log.Error(ctx, "failed to create label", "err", err)
					continue
				}
				// Publish our generated label type — bus consumers (e.g. the
				// media ban watcher) type-switch on it, not on indigo's.
				busLabel := &comatproto.LabelDefs_Label{}
				if err := busLabel.UnmarshalCBOR(bytes.NewReader(bs.Bytes())); err != nil {
					log.Error(ctx, "failed to decode label for bus publish", "err", err)
					continue
				}
				atsync.Bus.Publish(targetDID, busLabel)
			}
			return nil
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

	<-ctx.Done()

	return nil

}
