package director

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/bluesky-social/indigo/util"
	"github.com/bluesky-social/indigo/xrpc"
	"github.com/google/uuid"
	glex "github.com/streamplace/glex/runtime"
	"github.com/streamplace/oatproxy/pkg/oatproxy"
	"golang.org/x/sync/errgroup"
	"gorm.io/gorm"
	"stream.place/streamplace/pkg/appbsky"
	"stream.place/streamplace/pkg/aqhttp"
	"stream.place/streamplace/pkg/aqtime"
	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/bus"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/livepeer"
	"stream.place/streamplace/pkg/localdb"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/renditions"
	"stream.place/streamplace/pkg/replication"
	"stream.place/streamplace/pkg/spaces"
	"stream.place/streamplace/pkg/spmetrics"
	"stream.place/streamplace/pkg/statedb"
	"stream.place/streamplace/pkg/thumbnail"
	"stream.place/streamplace/pkg/transcode"
	"stream.place/streamplace/pkg/vod"
)

type StreamSession struct {
	// Publication order for the source segments (WebRTC, peers) and for
	// the transcoded renditions: see lane.
	sourceLane, renditions *lane
	mm                     *media.MediaManager
	mod                    model.Model
	cli                    *config.CLI
	bus                    *bus.Bus
	op                     *oatproxy.OATProxy
	lp                     *livepeer.LivepeerSession
	repoDID                string
	segmentChan            chan struct{}
	lastStatus             time.Time
	lastStatusCID          *string
	lastOriginTime         time.Time
	localDB                localdb.LocalDB
	streamReceivedNotified bool

	// Channels for background workers
	statusUpdateChan     chan struct{} // Signal to update status
	originUpdateChan     chan struct{} // Signal to update broadcast origin
	livestreamUpdateChan chan struct{} // Signal to update livestream
	viewCountUpdateChan  chan struct{} // Signal to update view count in server repo

	g          *errgroup.Group
	started    chan struct{}
	ctx        context.Context
	packets    []bus.PacketizedSegment
	statefulDB *statedb.StatefulDB
	replicator replication.Replicator
	atsync     *atproto.ATProtoSynchronizer
	vodStore   blob.Store

	lastLivestreamTime time.Time
	lastViewCountTime  time.Time
	s3Mu               sync.Mutex
	s3Uploader         liveRecorder
	s3Prev             chan struct{} // closed when the latest S3 operation is done; see s3InOrder
	// s3Livestream is the place.stream.livestream record the latest recorded
	// segment was signed under, and s3LivestreamURI the URI that tags it; see
	// recordingLivestreamURI. Dispatch goroutine only.
	s3Livestream    *placestream.Livestream
	s3LivestreamURI string
	// s3Pending counts the s3Uploader's queued segment workers.
	s3Pending sync.WaitGroup
	// recordVOD is whether the streamer wants a VOD, as of vodChecked. Dispatch
	// goroutine only.
	recordVOD  bool
	vodChecked time.Time
	// recording is what the current recording object is for, and recordingCut
	// when it was last cut over. Written in s3InOrder.
	recording    atomic.Pointer[sessionRecording]
	recordingCut time.Time
	recordings   *vod.Recordings
	tracksPrev   chan struct{} // closed when the latest extendTracks is done
	// roles enters the session into the stream's jobs once; see startRoles.
	// originRoles is separate: it starts on the first segment that makes
	// this node an origin for the stream (see startOriginRoles).
	roles, originRoles sync.Once
	// transcoding is the transcode role's context while this node holds the
	// role, nil otherwise. Transcodes run under it, so a node that loses
	// the role drops the ones in flight rather than pay for them alongside
	// the new holder.
	transcoding     atomic.Pointer[context.Context]
	transcodeEngine transcode.Engine
	transcodeSeq    atomic.Uint64
	transcodeBusy   atomic.Bool
}

// bitrateMargin is the wiggle room over the configured maximum before a stream
// is disconnected, so an occasional spiky GoP (e.g. a scene cut) doesn't kill an
// otherwise-compliant stream.
const bitrateMargin = 1.1

// exceedsMaxBitrate returns a segment's bitrate (bits/sec, from its emitted size
// and duration) and whether that exceeds maxBitrate (bits/sec) by more than
// bitrateMargin. maxBitrate <= 0 disables the check; a non-positive duration
// can't yield a meaningful rate, so it never counts as exceeding.
func exceedsMaxBitrate(dataLen int, durationNS int64, maxBitrate int) (int, bool) {
	if maxBitrate <= 0 || durationNS <= 0 {
		return 0, false
	}
	seconds := float64(durationNS) / float64(time.Second)
	bitrate := int(float64(dataLen) * 8 / seconds)
	return bitrate, float64(bitrate) > float64(maxBitrate)*bitrateMargin
}

func (ss *StreamSession) Start(ctx context.Context, notif *media.NewSegmentNotification) error {
	ctx, cancel := context.WithCancel(ctx)
	defer ss.mm.EndCaptionSession(notif.Segment.RepoDID)
	spmetrics.StreamSessions.WithLabelValues(notif.Segment.RepoDID).Inc()
	ss.g, ctx = errgroup.WithContext(ctx)
	sid := livepeer.RandomTrailer(8)
	ctx = log.WithLogValues(ctx, "sid", sid, "streamer", notif.Segment.RepoDID)
	ss.ctx = ctx
	log.Log(ctx, "starting stream session")
	defer cancel()
	spseg, err := notif.Segment.ToStreamplaceSegment()
	if err != nil {
		return fmt.Errorf("could not convert segment to streamplace segment: %w", err)
	}
	var allRenditions renditions.Renditions

	if ss.cli.LivepeerGatewayURL != "" {
		allRenditions, err = renditions.GenerateRenditionsFrom(spseg, ss.cli.RenditionLadder())
	} else {
		allRenditions = []renditions.Rendition{}
	}
	if err != nil {
		return err
	}
	if spseg.Duration == nil {
		return fmt.Errorf("segment duration is required to calculate bitrate")
	}
	dur := time.Duration(*spseg.Duration)
	byteLen := len(notif.Data)
	bitrate := int(float64(byteLen) / dur.Seconds() * 8)
	sourceRendition := renditions.Rendition{
		Name:    "source",
		Bitrate: bitrate,
		Width:   spseg.Video[0].Width,
		Height:  spseg.Video[0].Height,
	}
	allRenditions = append([]renditions.Rendition{sourceRendition}, allRenditions...)
	allRenditions = append(allRenditions, renditions.AudioRendition)

	close(ss.started)
	// Live recording, multistream targets and transcoding are jobs for
	// exactly one node: the nodes carrying the stream that can do one
	// contend for it, and the leases decide (see roles.go).
	ss.startRoles(notif.Segment.RepoDID)
	if ss.ingestOrigin(notif.Local) {
		ss.startOriginRoles(notif.Segment.RepoDID)
	}

	// Start background workers for status, origin, and livestream updates
	ss.g.Go(func() error {
		return ss.statusUpdateLoop(ctx, spseg.Creator)
	})
	ss.g.Go(func() error {
		return ss.originUpdateLoop(ctx)
	})
	ss.g.Go(func() error {
		return ss.livestreamUpdateLoop(ctx, spseg.Creator)
	})
	ss.g.Go(func() error {
		return ss.viewCountUpdateLoop(ctx, spseg.Creator)
	})

	for {
		select {
		case <-ss.segmentChan:
			// reset timer
		case <-ctx.Done():
			// Every in-flight session goroutine finishes here, the role
			// loops that put the stream's jobs down included.
			return ss.g.Wait()
		// case <-time.After(time.Minute * 1):
		case <-time.After(ss.cli.StreamSessionTimeout):
			log.Log(ctx, "stream session timeout, shutting down", "timeout", ss.cli.StreamSessionTimeout)
			spmetrics.StreamSessions.WithLabelValues(notif.Segment.RepoDID).Dec()
			for _, r := range allRenditions {
				ss.bus.EndSession(ctx, spseg.Creator, r.Name)
			}
			ss.Go(ctx, func() error {
				return ss.DeleteStatus(spseg.Creator)
			})
			// Signal background workers to stop
			cancel()
		}
	}
}

// Execute a goroutine in the context of the stream session. Errors are
// non-fatal; if you actually want to melt the universe on an error you
// should panic()
func (ss *StreamSession) Go(ctx context.Context, f func() error) {
	<-ss.started
	ss.g.Go(func() error {
		err := f()
		if err != nil {
			log.Error(ctx, "error in stream_session goroutine", "error", err)
		}
		return nil
	})
}

// ingestOrigin reports whether this node is the origin of a stream it
// ingests (local): it is unless it pushes its streams to --peers. Those
// peers are then the origin, the nodes the station pulls the stream from
// and that transcode it; the pusher is typically behind NAT, out of their
// reach (see docs/moq.md).
func (ss *StreamSession) ingestOrigin(local bool) bool {
	return local && len(ss.cli.Peers) == 0
}

func (ss *StreamSession) NewSegment(ctx context.Context, notif *media.NewSegmentNotification) error {
	<-ss.started
	go func() {
		select {
		case <-ss.ctx.Done():
			return
		case ss.segmentChan <- struct{}{}:
		}
	}()
	aqt := aqtime.FromTime(notif.Segment.StartTime)
	ctx = log.WithLogValues(ctx, "segID", notif.Segment.ID, "repoDID", notif.Segment.RepoDID, "timestamp", aqt.FileSafeString())

	// Enforce the node's max live bitrate, inferred per emitted segment. A stream
	// over the limit (plus a margin for spiky GoPs) is kicked: the StreamKick both
	// tears the ingest down — via watchKeyRevocation, on every ingest path
	// including isolated workers — and surfaces a place.stream.error "problem" to
	// the streamer's dashboard explaining the disconnect.
	//
	// We kick on EVERY over-limit segment, not once per session: the kick only
	// ends the ingest connection, not this director session (which lingers until
	// StreamSessionTimeout). If we latched it, an encoder that auto-reconnects
	// within that window would reuse this session and stream on unchecked. The
	// early return keeps the over-limit segment from being distributed, so no
	// healthy segment overwrites the dashboard problem until the streamer fixes
	// their bitrate and reconnects clean — at which point findProblems clears it.
	// The client dedupes place.stream.error by code, so repeated kicks surface as
	// a single persistent problem.
	if bitrate, exceeded := exceedsMaxBitrate(len(notif.Data), notif.Segment.MediaData.Duration, ss.cli.MaximumLiveBitrate); exceeded {
		log.Log(ctx, "live bitrate exceeded maximum, disconnecting stream",
			"streamer", notif.Segment.RepoDID, "bitrate", bitrate, "max", ss.cli.MaximumLiveBitrate)
		ss.bus.Publish(notif.Segment.RepoDID, media.NewStreamKick(
			"bitrate",
			fmt.Sprintf("Your stream's bitrate (%d kbps) exceeds this server's maximum of %d kbps. Lower your encoder's bitrate to keep streaming.",
				bitrate/1000, ss.cli.MaximumLiveBitrate/1000),
		))
		return nil
	}

	notif.Segment.MediaData.Size = len(notif.Data)
	err := ss.localDB.CreateSegment(notif.Segment)
	if err != nil {
		return fmt.Errorf("could not add segment to database: %w", err)
	}
	spseg, err := notif.Segment.ToStreamplaceSegment()
	if err != nil {
		return fmt.Errorf("could not convert segment to streamplace segment: %w", err)
	}

	// A session that began with replicated segments (this node syndicated
	// the stream) and then receives local ones is already in the running
	// for the stream's jobs: contention starts on the first segment of
	// either kind. Recording and transcoding are contended for only once
	// this node is an origin for the stream (see startOriginRoles).
	ss.startRoles(spseg.Creator)
	origin := ss.ingestOrigin(notif.Local) || ss.replicator.ReceivesPush(spseg.Creator)
	if origin {
		ss.startOriginRoles(spseg.Creator)
	}

	// stream.received is enqueued once per StreamSession when the first local media segment is accepted.
	if notif.Local && !ss.streamReceivedNotified {
		ss.streamReceivedNotified = true
		ss.Go(ctx, func() error {
			task := &statedb.StreamReceivedTask{
				StreamerDID: spseg.Creator,
			}
			_, err := ss.statefulDB.EnqueueTask(ctx, statedb.TaskStreamReceived, task, statedb.WithTaskKey(fmt.Sprintf("stream-received::%s::%s", spseg.Creator, notif.Segment.ID)))
			if err != nil {
				log.Error(ctx, "failed to enqueue stream.received task", "err", err)
			}
			return nil
		})
	}

	// Record to S3 for live-to-VOD only while the stream is live (an un-ended
	// place.stream.livestream record exists -> the segment is published).
	// Segments that arrive before "go live" or after the livestream ends are
	// NOT recorded: pushing them produced over-long VODs (the post-stop tail
	// got absorbed into the recording). The moment publishing stops we complete
	// the current object so it's immediately finalize-able instead of lingering
	// un-completed (which made finalize report "no recorded S3 segments").
	// Both are no-ops on a node that does not hold the record role.
	var recMode recordingMode
	if notif.Metadata.Published {
		recMode = ss.s3Upload(ctx, notif)
	} else {
		ss.s3Cutover(ctx)
	}

	ss.bus.Publish(spseg.Creator, spseg)
	// Claimed here, in arrival order, so the source segments publish in it
	// however long each one's packetizing takes.
	sourceTurn := ss.sourceLane.turn()
	ss.Go(ctx, func() error {
		return ss.AddPlaybackSegment(ctx, spseg, "source", &bus.Seg{
			Filepath:  notif.Segment.ID,
			Data:      notif.Data,
			Muxl:      notif.Muxl,
			Published: notif.Metadata.Published,
		}, sourceTurn)
	})

	if ss.ingestOrigin(notif.Local) {
		ss.Go(ctx, func() error {
			// The row carries what a peer cannot derive from our DID: where
			// we serve this stream over MoQ (see websocketrep.originViewForRow).
			origin := placestream.BroadcastOrigin{Streamer: spseg.Creator}
			if err := ss.replicator.BuildOriginRecord(&origin); err != nil {
				return fmt.Errorf("could not build origin record: %w", err)
			}
			var moqURL string
			if origin.MoqURL != nil {
				moqURL = *origin.MoqURL
			}
			return ss.statefulDB.UpsertBroadcastOrigin(spseg.Creator, ss.cli.ServerDID(), moqURL, time.Now())
		})
	}

	if ss.cli.Thumbnail {
		ss.Go(ctx, func() error {
			return ss.Thumbnail(ctx, spseg.Creator, notif)
		})
	}

	// everything else is for published segments
	if !notif.Metadata.Published {
		return nil
	}

	if notif.Local {
		ss.UpdateBroadcastOrigin(ctx)
		ss.UpdateLivestream(ctx, spseg.Creator)
	}
	// The live status links to the node viewers watch, so a pusher leaves it to its peers.
	if origin {
		ss.UpdateStatus(ctx, spseg.Creator)
	}
	ss.UpdateViewCount(ctx)
	// Transcoding is a job for the node holding the transcode role; every
	// other node carrying the stream receives the renditions from it.
	if role := ss.transcoding.Load(); role != nil {
		// Claimed in arrival order: the renditions publish in it however
		// the gateway's round trips finish.
		renditionTurn := ss.renditions.turn()
		ss.Go(ctx, func() error {
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			defer context.AfterFunc(*role, cancel)()
			start := time.Now()
			err := ss.Transcode(ctx, spseg, notif, renditionTurn, recMode)
			took := time.Since(start)
			spmetrics.QueuedTranscodeDuration.WithLabelValues(spseg.Creator).Set(float64(took.Milliseconds()))
			return err
		})
	}

	// trigger a notification blast if this is a new livestream
	if notif.Metadata.Livestream != nil {
		ss.Go(ctx, func() error {
			r, err := ss.mod.GetRepoByHandleOrDID(spseg.Creator)
			if err != nil {
				return fmt.Errorf("failed to get repo: %w", err)
			}
			livestreamModel, err := ss.mod.GetLatestLivestreamForRepo(spseg.Creator)
			if err != nil {
				return fmt.Errorf("failed to get latest livestream for repo: %w", err)
			}
			if livestreamModel == nil {
				log.Warn(ctx, "no livestream found, skipping notification blast", "repoDID", spseg.Creator)
				return nil
			}
			lsv, err := livestreamModel.ToLivestreamView()
			if err != nil {
				return fmt.Errorf("failed to convert livestream to streamplace livestream: %w", err)
			}
			if !shouldNotify(lsv) {
				log.Debug(ctx, "is not set to notify", "repoDID", spseg.Creator)
				return nil
			}
			task := &statedb.NotificationTask{
				Livestream: *lsv,
				PDSURL:     r.PDS,
			}
			cp, err := ss.mod.GetChatProfile(ctx, spseg.Creator)
			if err != nil {
				return fmt.Errorf("failed to get chat profile: %w", err)
			}
			if cp != nil {
				spcp, err := cp.ToStreamplaceChatProfile()
				if err != nil {
					return fmt.Errorf("failed to convert chat profile to streamplace chat profile: %w", err)
				}
				task.ChatProfile = spcp
			}

			_, err = ss.statefulDB.EnqueueTask(ctx, statedb.TaskNotification, task, statedb.WithTaskKey(fmt.Sprintf("notification-blast::%s", lsv.Uri)))
			if err != nil {
				log.Error(ctx, "failed to enqueue notification task", "err", err)
			}
			return nil
		})
	} else {
		log.Warn(ctx, "no livestream detected in stream, skipping notification blast", "repoDID", spseg.Creator)
	}

	return nil
}

func shouldNotify(lsv *placestream.Livestream_LivestreamView) bool {
	lsvr, ok := lsv.Record.Val.(*placestream.Livestream)
	if !ok {
		return true
	}
	if lsvr.NotificationSettings == nil {
		return true
	}
	settings := lsvr.NotificationSettings
	if settings.PushNotification == nil {
		return true
	}
	return *settings.PushNotification
}

// thumbnailInterval is how often we refresh a user's thumbnail while they're
// live. A missing or older thumbnail (e.g. the user just went live) is
// regenerated immediately on the next segment.
const thumbnailInterval = 12 * time.Second

func (ss *StreamSession) Thumbnail(ctx context.Context, repoDID string, not *media.NewSegmentNotification) error {
	lock := thumbnail.GetThumbnailLock(repoDID)
	if !lock.TryLock() {
		// we're already generating a thumbnail for this user, skip
		return nil
	}
	defer lock.Unlock()

	published := not.Metadata.Published
	if mt, ok := ss.cli.ThumbnailModTime(repoDID, published); ok && time.Since(mt) < thumbnailInterval {
		// current thumbnail is still fresh, keep it
		return nil
	}

	return ss.cli.ThumbnailWrite(repoDID, published, func(w io.Writer) error {
		return media.SegmentThumbnail(ctx, not.Muxl, w, "jpeg")
	})
}

// UpdateStatus signals the background worker to update status (non-blocking)
func (ss *StreamSession) UpdateStatus(ctx context.Context, repoDID string) {
	select {
	case ss.statusUpdateChan <- struct{}{}:
	default:
		// Channel full, signal already pending
	}
}

// statusUpdateLoop runs as a background goroutine for the session lifetime
func (ss *StreamSession) statusUpdateLoop(ctx context.Context, repoDID string) error {
	ctx = log.WithLogValues(ctx, "func", "statusUpdateLoop")
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ss.statusUpdateChan:
			if time.Since(ss.lastStatus) < time.Minute {
				log.Debug(ctx, "not updating status, last status was less than 1 minute ago")
				continue
			}
			if err := ss.doUpdateStatus(ctx, repoDID); err != nil {
				log.Error(ctx, "failed to update status", "error", err)
			}
		}
	}
}

// doUpdateStatus performs the actual status update work
func (ss *StreamSession) doUpdateStatus(ctx context.Context, repoDID string) error {
	ctx = log.WithLogValues(ctx, "func", "doUpdateStatus")

	client, err := ss.GetClientByDID(repoDID, atproto.ScopeBskyActorStatus)
	if errors.Is(err, statedb.ErrNoSessionWithScope) || errors.Is(err, gorm.ErrRecordNotFound) {
		log.Debug(ctx, "no session with Bluesky status permission, skipping live status update", "repoDID", repoDID)
		ss.lastStatus = time.Now()
		return nil
	}
	if err != nil {
		return fmt.Errorf("could not get xrpc client: %w", err)
	}

	ls, err := ss.mod.GetLatestLivestreamForRepo(repoDID)
	if err != nil {
		return fmt.Errorf("could not get latest livestream for repoDID: %w", err)
	}
	if ls == nil {
		log.Debug(ctx, "no livestream found, skipping status update", "repoDID", repoDID)
		return nil
	}
	lsv, err := ls.ToLivestreamView()
	if err != nil {
		return fmt.Errorf("could not convert livestream to streamplace livestream: %w", err)
	}

	lsvr, ok := lsv.Record.Val.(*placestream.Livestream)
	if !ok {
		return fmt.Errorf("livestream is not a streamplace livestream")
	}
	thumb := lsvr.Thumb

	repo, err := ss.mod.GetRepoByHandleOrDID(repoDID)
	if err != nil {
		return fmt.Errorf("could not get repo for repoDID: %w", err)
	}

	lsr, ok := lsv.Record.Val.(*placestream.Livestream)
	if !ok {
		return fmt.Errorf("livestream is not a streamplace livestream")
	}

	if ss.cli.BroadcasterHost == "" {
		log.Debug(ctx, "no broadcaster host configured, skipping status update", "repoDID", repoDID)
		return nil
	}

	name := model.HandleOrDID(repo.Handle, repo.DID)
	mention := name
	if model.IsUsableHandle(repo.Handle) {
		mention = "@" + name
	}
	canonicalUrl := fmt.Sprintf("https://%s/%s", ss.cli.BroadcasterHost, name)

	if lsr.CanonicalUrl != nil {
		canonicalUrl = *lsr.CanonicalUrl
	}

	actorStatusEmbed := appbsky.ActorStatus_Embed{
		EmbedExternal: &appbsky.EmbedExternal{
			External: appbsky.EmbedExternal_External{
				Title:       lsr.Title,
				Uri:         canonicalUrl,
				Description: fmt.Sprintf("%s is 🔴LIVE on %s", mention, ss.cli.BroadcasterHost),
				Thumb:       thumb,
			},
		},
	}

	duration := int64(10)
	status := appbsky.ActorStatus{
		Status:          "app.bsky.actor.status#live",
		DurationMinutes: &duration,
		Embed:           &actorStatusEmbed,
		CreatedAt:       time.Now().Format(time.RFC3339),
	}

	var swapRecord *string
	getOutput := comatproto.RepoGetRecord_Output{}
	err = client.Do(ctx, xrpc.Query, "application/json", "com.atproto.repo.getRecord", map[string]any{
		"repo":       repoDID,
		"collection": "app.bsky.actor.status",
		"rkey":       "self",
	}, nil, &getOutput)
	if err != nil {
		xErr, ok := err.(*xrpc.Error)
		if !ok {
			return fmt.Errorf("could not get record: %w", err)
		}
		if xErr.StatusCode != 400 { // yes, they return "400" for "not found"
			return fmt.Errorf("could not get record: %w", err)
		}
		log.Debug(ctx, "record not found, creating", "repoDID", repoDID)
	} else {
		log.Debug(ctx, "got record", "record", getOutput)
		swapRecord = getOutput.Cid
	}

	inp := comatproto.RepoPutRecord_Input{
		Collection: "app.bsky.actor.status",
		Record:     &glex.LexiconTypeDecoder{Val: &status},
		Rkey:       "self",
		Repo:       repoDID,
		SwapRecord: swapRecord,
	}
	out := comatproto.RepoPutRecord_Output{}

	ss.lastStatusCID = &out.Cid

	err = client.Do(ctx, xrpc.Procedure, "application/json", "com.atproto.repo.putRecord", map[string]any{}, inp, &out)
	if err != nil {
		return fmt.Errorf("could not create record: %w", err)
	}
	log.Debug(ctx, "created status record", "out", out)

	ss.lastStatus = time.Now()

	return nil
}

var livestreamUpdateInterval = time.Second * 30

// UpdateLivestream signals the background worker to update the livestream record (non-blocking)
func (ss *StreamSession) UpdateLivestream(ctx context.Context, repoDID string) {
	select {
	case ss.livestreamUpdateChan <- struct{}{}:
		log.Debug(ctx, "livestream update signal sent")
	default:
		log.Debug(ctx, "livestream update channel full, signal already pending")
		// Channel full, signal already pending
	}
}

// livestreamUpdateLoop runs as a background goroutine for the session lifetime
func (ss *StreamSession) livestreamUpdateLoop(ctx context.Context, repoDID string) error {
	ctx = log.WithLogValues(ctx, "func", "livestreamUpdateLoop")
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ss.livestreamUpdateChan:
			if time.Since(ss.lastLivestreamTime) < livestreamUpdateInterval {
				log.Debug(ctx, "not updating livestream, last livestream was less than 30 seconds ago")
				continue
			}
			if err := ss.doUpdateLivestream(ctx, repoDID); err != nil {
				log.Error(ctx, "failed to update livestream", "error", err)
			}
		}
	}
}

// doUpdateLivestream performs the actual livestream record update work
func (ss *StreamSession) doUpdateLivestream(ctx context.Context, repoDID string) error {
	ctx = log.WithLogValues(ctx, "func", "doUpdateLivestream")

	lastLivestream, err := ss.mod.GetLatestLivestreamForRepo(repoDID)
	if err != nil {
		return fmt.Errorf("could not get latest livestream for repoDID: %w", err)
	}
	if lastLivestream == nil {
		log.Debug(ctx, "no livestream found, skipping livestream update")
		return nil
	}
	lsv, err := lastLivestream.ToLivestreamView()
	if err != nil {
		return fmt.Errorf("could not convert livestream to streamplace livestream: %w", err)
	}
	lsvr, ok := lsv.Record.Val.(*placestream.Livestream)
	if !ok {
		return fmt.Errorf("livestream is not a streamplace livestream")
	}

	aturi, err := syntax.ParseATURI(lastLivestream.URI)
	if err != nil {
		return fmt.Errorf("could not parse livestream URI: %w", err)
	}

	client, err := ss.GetClientByDID(ss.repoDID)
	if err != nil {
		return fmt.Errorf("could not get xrpc client for repoDID: %w", err)
	}

	var swapRecord *string
	getOutput := comatproto.RepoGetRecord_Output{}
	err = client.Do(ctx, xrpc.Query, "application/json", "com.atproto.repo.getRecord", map[string]any{
		"repo":       repoDID,
		"collection": "place.stream.livestream",
		"rkey":       aturi.RecordKey().String(),
	}, nil, &getOutput)
	if err != nil {
		return fmt.Errorf("could not get record: %w", err)
	}
	log.Debug(ctx, "got record", "record", getOutput)
	swapRecord = getOutput.Cid

	now := time.Now().UTC().Format(util.ISO8601)
	lsvr.LastSeenAt = &now

	inp := comatproto.RepoPutRecord_Input{
		Collection: "place.stream.livestream",
		Record:     &glex.LexiconTypeDecoder{Val: lsvr},
		Rkey:       aturi.RecordKey().String(),
		Repo:       ss.repoDID,
		SwapRecord: swapRecord,
	}
	out := comatproto.RepoPutRecord_Output{}

	err = client.Do(ctx, xrpc.Procedure, "application/json", "com.atproto.repo.putRecord", map[string]any{}, inp, &out)
	if err != nil {
		return fmt.Errorf("could not update livestream record: %w", err)
	}

	log.Debug(ctx, "updated livestream record", "uri", lastLivestream.URI)
	ss.lastLivestreamTime = time.Now()

	return nil
}

func (ss *StreamSession) DeleteStatus(repoDID string) error {
	// need a special extra context because the stream session context is already cancelled
	// No lock needed - this runs during teardown after the background worker has exited
	ctx := log.WithLogValues(context.Background(), "func", "DeleteStatus", "repoDID", repoDID)
	if ss.lastStatusCID == nil {
		log.Debug(ctx, "no status cid to delete")
		return nil
	}
	inp := comatproto.RepoDeleteRecord_Input{
		Collection: "app.bsky.actor.status",
		Rkey:       "self",
		Repo:       repoDID,
	}
	inp.SwapRecord = ss.lastStatusCID
	out := comatproto.RepoDeleteRecord_Output{}

	client, err := ss.GetClientByDID(repoDID, atproto.ScopeBskyActorStatus)
	if err != nil {
		return fmt.Errorf("could not get xrpc client: %w", err)
	}

	err = client.Do(ctx, xrpc.Procedure, "application/json", "com.atproto.repo.deleteRecord", map[string]any{}, inp, &out)
	if err != nil {
		return fmt.Errorf("could not delete record: %w", err)
	}

	ss.lastStatusCID = nil
	return nil
}

var originUpdateInterval = time.Second * 30

// UpdateBroadcastOrigin signals the background worker to update origin (non-blocking)
func (ss *StreamSession) UpdateBroadcastOrigin(ctx context.Context) {
	select {
	case ss.originUpdateChan <- struct{}{}:
	default:
		// Channel full, signal already pending
	}
}

// originUpdateLoop runs as a background goroutine for the session lifetime
func (ss *StreamSession) originUpdateLoop(ctx context.Context) error {
	ctx = log.WithLogValues(ctx, "func", "originUpdateLoop")
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ss.originUpdateChan:
			if time.Since(ss.lastOriginTime) < originUpdateInterval {
				log.Debug(ctx, "not updating origin, last origin was less than 30 seconds ago")
				continue
			}
			if err := ss.doUpdateBroadcastOrigin(ctx); err != nil {
				log.Error(ctx, "failed to update broadcast origin", "error", err)
			}
		}
	}
}

// doUpdateBroadcastOrigin performs the actual broadcast origin update work
func (ss *StreamSession) doUpdateBroadcastOrigin(ctx context.Context) error {
	ctx = log.WithLogValues(ctx, "func", "doUpdateBroadcastOrigin")

	broadcaster := fmt.Sprintf("did:web:%s", ss.cli.BroadcasterHost)
	origin := placestream.BroadcastOrigin{
		Streamer:    ss.repoDID,
		Server:      fmt.Sprintf("did:web:%s", ss.cli.ServerHost),
		Broadcaster: &broadcaster,
		UpdatedAt:   time.Now().UTC().Format(util.ISO8601),
	}
	err := ss.replicator.BuildOriginRecord(&origin)
	if err != nil {
		return fmt.Errorf("could not build origin record: %w", err)
	}

	client, err := ss.GetClientByDID(ss.repoDID)
	if err != nil {
		return fmt.Errorf("could not get xrpc client for repoDID: %w", err)
	}

	rkey := fmt.Sprintf("%s::did:web:%s", ss.repoDID, ss.cli.ServerHost)

	var swapRecord *string
	getOutput := comatproto.RepoGetRecord_Output{}
	err = client.Do(ctx, xrpc.Query, "application/json", "com.atproto.repo.getRecord", map[string]any{
		"repo":       ss.repoDID,
		"collection": "place.stream.broadcast.origin",
		"rkey":       rkey,
	}, nil, &getOutput)
	if err != nil {
		xErr, ok := err.(*xrpc.Error)
		if !ok {
			return fmt.Errorf("could not get record: %w", err)
		}
		if xErr.StatusCode != 400 { // yes, they return "400" for "not found"
			return fmt.Errorf("could not get record: %w", err)
		}
		log.Debug(ctx, "record not found, creating", "repoDID", ss.repoDID)
	} else {
		log.Debug(ctx, "got record", "record", getOutput)
		swapRecord = getOutput.Cid
	}

	inp := comatproto.RepoPutRecord_Input{
		Collection: "place.stream.broadcast.origin",
		Record:     &glex.LexiconTypeDecoder{Val: &origin},
		Rkey:       rkey,
		Repo:       ss.repoDID,
		SwapRecord: swapRecord,
	}
	out := comatproto.RepoPutRecord_Output{}

	err = client.Do(ctx, xrpc.Procedure, "application/json", "com.atproto.repo.putRecord", map[string]any{}, inp, &out)
	if err != nil {
		return fmt.Errorf("could not create record: %w", err)
	}

	ss.lastOriginTime = time.Now()
	return nil
}

var viewCountUpdateInterval = time.Second * 30

// UpdateViewCount signals the background worker to update the view count in the server repo (non-blocking)
func (ss *StreamSession) UpdateViewCount(ctx context.Context) {
	select {
	case ss.viewCountUpdateChan <- struct{}{}:
	default:
		// Channel full, signal already pending
	}
}

// viewCountUpdateLoop runs as a background goroutine for the session lifetime
func (ss *StreamSession) viewCountUpdateLoop(ctx context.Context, repoDID string) error {
	ctx = log.WithLogValues(ctx, "func", "viewCountUpdateLoop")
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ss.viewCountUpdateChan:
			if time.Since(ss.lastViewCountTime) < viewCountUpdateInterval {
				log.Debug(ctx, "not updating view count, last update was less than 30 seconds ago")
				continue
			}
			if err := ss.doUpdateViewCount(ctx, repoDID); err != nil {
				log.Error(ctx, "failed to update view count", "error", err)
			}
		}
	}
}

// doUpdateViewCount writes the current view count to the server's atproto repo
func (ss *StreamSession) doUpdateViewCount(ctx context.Context, repoDID string) error {
	ctx = log.WithLogValues(ctx, "func", "doUpdateViewCount")

	count := spmetrics.GetViewCount(repoDID)
	now := time.Now().UTC().Format(util.ISO8601)
	rkey := fmt.Sprintf("%s::%s", repoDID, ss.cli.ServerDID())

	vc := &placestream.LiveViewerCount{
		LexiconTypeID: constants.PLACE_STREAM_LIVE_VIEWERCOUNT,
		Count:         int64(count),
		Server:        ss.cli.ServerDID(),
		Streamer:      repoDID,
		UpdatedAt:     &now,
	}

	err := atproto.CommitServerRepoRecord(ctx, ss.cli, constants.PLACE_STREAM_LIVE_VIEWERCOUNT, rkey, vc)
	if err != nil {
		return fmt.Errorf("could not commit view count record: %w", err)
	}

	log.Debug(ctx, "updated view count", "streamer", repoDID, "count", count, "rkey", rkey)
	ss.lastViewCountTime = time.Now()
	return nil
}

func (ss *StreamSession) Transcode(ctx context.Context, spseg *placestream.Segment, notif *media.NewSegmentNotification, tn *turn, recMode recordingMode) error {
	if ss.transcodeEngine != nil {
		return ss.transcodeWithEngine(ctx, spseg, notif, tn, recMode)
	}
	// Released on every exit: a segment that is skipped or fails must not
	// hold the ones behind it.
	defer tn.release()
	if renditions.H264Source(spseg) == nil {
		spmetrics.TranscodeSkippedNoH264Total.Inc()
		log.Debug(ctx, "transcode: skipped, segment has no h264 video track")
		return nil
	}
	data := notif.Data
	if len(notif.Muxl) > 0 {
		// Hand the transcoder the Opus presentation: it muxes that audio
		// back into every rendition, and the WebRTC packetizer the
		// renditions feed needs Opus (an RTMP source's first audio is AAC).
		if opus, err := media.PresentationWithOpus(ctx, notif.Muxl); err == nil {
			data = opus
		} else {
			log.Warn(ctx, "transcode: could not select opus audio, using the presentation as is", "error", err)
		}
	}
	rs, err := renditions.GenerateRenditionsFrom(spseg, ss.cli.RenditionLadder())
	if err != nil {
		return fmt.Errorf("failed to generated renditions: %w", err)
	}
	if len(rs) == 0 {
		log.Debug(ctx, "transcode: skipped, no rendition to make")
		return nil
	}

	if ss.lp == nil {
		var err error
		ss.lp, err = livepeer.NewLivepeerSession(ctx, ss.cli, spseg.Creator, ss.cli.LivepeerGatewayURL)
		if err != nil {
			return err
		}

	}
	spmetrics.TranscodeAttemptsTotal.Inc()
	segs, err := ss.lp.PostSegmentToGateway(ctx, data, spseg, rs)
	if ctx.Err() != nil {
		// The transcode role was lost mid-request: its new holder does
		// the job.
		return nil
	}
	if errors.Is(err, livepeer.ErrBacklog) {
		spmetrics.TranscodeSkippedTotal.Inc()
		log.Debug(ctx, "transcode: skipped, transcoder is behind")
		return nil
	}
	if errors.Is(err, livepeer.ErrNoKeyframe) {
		spmetrics.TranscodeSkippedNoKeyframeTotal.Inc()
		log.Warn(ctx, "transcode: skipped, segment does not start with an IDR", "segment", notif.Segment.ID)
		return nil
	}
	if err != nil {
		spmetrics.TranscodeErrorsTotal.Inc()
		return err
	}
	if len(rs) != len(segs) {
		spmetrics.TranscodeErrorsTotal.Inc()
		return fmt.Errorf("expected %d renditions, got %d", len(rs), len(segs))
	}
	spmetrics.TranscodeSuccessesTotal.Inc()
	aqt, err := aqtime.FromString(spseg.StartTime)
	if err != nil {
		return err
	}
	// Everything the renditions publish as is prepared first, concurrently
	// where it can be; then the segment takes its turn and publishes all
	// of it at once, so every consumer sees renditions in source order.
	var addendum []byte
	if len(notif.Muxl) > 0 {
		inputs := make([]media.RenditionInput, len(segs))
		for i, seg := range segs {
			inputs[i] = media.RenditionInput{Name: rs[i].Name, MP4: seg}
		}
		addendum, err = ss.mm.MintVideoRenditions(ctx, notif.Muxl, inputs)
		if err != nil {
			log.Warn(ctx, "could not mint rendition tracks", "error", err)
			addendum = nil
		}
	}
	// The transcoder's output carries only the full mix; renditions play
	// with the source's own Opus tracks, stems included, wherever the
	// addendum lets them be paired.
	paired := ss.mm.PacketizeRenditions(ctx, notif.Muxl, addendum)
	playback := make([]*bus.Seg, len(segs))
	var pg errgroup.Group
	for i, seg := range segs {
		ctx := log.WithLogValues(ctx, "rendition", rs[i].Name)
		fd, err := ss.cli.SegmentFileCreate(spseg.Creator, aqt, fmt.Sprintf("%s.mp4", rs[i].Name))
		if err != nil {
			return fmt.Errorf("failed to create transcoded segment file: %w", err)
		}
		_, err = fd.Write(seg)
		fd.Close()
		if err != nil {
			return fmt.Errorf("failed to write transcoded segment file: %w", err)
		}
		playback[i] = &bus.Seg{
			Filepath: fd.Name(),
			Data:     seg,
			// Carries the source's state: WebRTC playback hands an
			// unpublished segment only to the streamer, and a rendition
			// with the flag unset was refused to every viewer.
			Published: notif.Metadata.Published,
		}
		if packet := paired[media.RenditionTrackID(i)]; packet != nil {
			playback[i].PacketizedData = packet
			continue
		}
		pg.Go(func() error {
			packet, err := media.Packetize(ctx, ss.cli, playback[i])
			if err != nil {
				log.Error(ctx, "failed to packetize rendition segment", "error", err)
				playback[i] = nil
				return nil
			}
			playback[i].PacketizedData = packet
			return nil
		})
	}
	_ = pg.Wait()

	if !tn.wait(ctx) || ctx.Err() != nil {
		// The segments behind this one gave up waiting and published, and
		// a rendition published now would arrive after newer ones; or the
		// transcode role was lost, and its new holder publishes.
		log.Warn(ctx, "rendition abandoned, not published", "rendition", "all", "roleLost", ctx.Err() != nil)
		return nil
	}
	if addendum != nil {
		// Into the live window (HLS variants), to live recording per-track streams,
		// and to peers pulling this stream (see subscribeSegments).
		ss.mm.FeedLiveRenditions(context.WithoutCancel(ctx), spseg.Creator, addendum, notif.Metadata.StartTime.Time(), notif.Metadata.Published)
		if notif.Metadata.Published {
			ss.s3UploadRendition(ctx, addendum, notif, recMode)
		}
		ss.bus.PublishSegment(ctx, spseg.Creator, media.RenditionsChannel, &bus.Seg{
			Muxl:      addendum,
			Published: notif.Metadata.Published,
		})
	}
	for i, seg := range playback {
		if seg == nil {
			continue
		}
		log.Debug(ctx, "publishing segment", "rendition", rs[i])
		ss.bus.PublishSegment(ctx, spseg.Creator, rs[i].Name, seg)
	}
	return nil
}

// transcodeWithEngine runs one live segment through the unified transcode.Engine
// using the runtime transcodeLadder branding key and distributes the signed
// canonical rendition addendum to live HLS, per-track recording, syndication,
// and WebRTC playback.
func (ss *StreamSession) transcodeWithEngine(ctx context.Context, spseg *placestream.Segment, notif *media.NewSegmentNotification, tn *turn, recMode recordingMode) error {
	defer tn.release()
	if len(notif.Muxl) == 0 || len(spseg.Video) == 0 {
		return nil
	}
	// Run at most one live encode pipeline per stream so slow software encoding
	// sheds load instead of piling up concurrent pipelines and latency.
	if !ss.transcodeBusy.CompareAndSwap(false, true) {
		log.Debug(ctx, "transcode: skipping live segment while previous encode is still running")
		return nil
	}
	defer ss.transcodeBusy.Store(false)

	v := spseg.Video[0]
	ladder := transcode.ResolveLadderForEngine(ss.statefulDB, ss.cli.BroadcasterDID(), ss.cli.TranscodeRenditions, ss.transcodeEngine)
	targets := transcode.TargetsForSource(ladder, int(v.Width), int(v.Height), v.Codec)
	if len(targets) == 0 {
		return nil
	}

	spmetrics.TranscodeAttemptsTotal.Inc()
	seq := ss.transcodeSeq.Add(1) - 1
	spec := transcode.JobSpec{
		JobID:     fmt.Sprintf("live-%s-%d", spseg.Creator, seq),
		Mode:      transcode.ModeLive,
		SourceDID: spseg.Creator,
		Targets:   targets,
	}

	inCh := make(chan transcode.Segment, 1)
	inCh <- transcode.Segment{TrackID: 1, Seq: seq, Data: notif.Muxl}
	close(inCh)

	outCh := make(chan transcode.Segment, len(targets))
	errCh := make(chan error, 1)
	go func() {
		defer close(outCh)
		errCh <- ss.transcodeEngine.Transcode(ctx, spec, inCh, outCh)
	}()

	var addendum []byte
	for seg := range outCh {
		addendum = append(addendum, seg.Data...)
	}
	if err := <-errCh; err != nil {
		if ctx.Err() != nil {
			return nil
		}
		spmetrics.TranscodeErrorsTotal.Inc()
		return err
	}
	if len(addendum) == 0 {
		return nil
	}
	spmetrics.TranscodeSuccessesTotal.Inc()

	paired := ss.mm.PacketizeRenditionsNamed(ctx, notif.Muxl, addendum)
	if !tn.wait(ctx) || ctx.Err() != nil {
		log.Warn(ctx, "rendition abandoned, not published", "rendition", "all", "roleLost", ctx.Err() != nil)
		return nil
	}
	ss.mm.FeedLiveRenditions(context.WithoutCancel(ctx), spseg.Creator, addendum, notif.Metadata.StartTime.Time(), notif.Metadata.Published)
	if notif.Metadata.Published {
		ss.s3UploadRendition(ctx, addendum, notif, recMode)
	}
	ss.bus.PublishSegment(ctx, spseg.Creator, media.RenditionsChannel, &bus.Seg{
		Muxl:      addendum,
		Published: notif.Metadata.Published,
	})
	for _, p := range paired {
		if p.Name == "" || p.Packet == nil {
			continue
		}
		ss.bus.PublishSegment(ctx, spseg.Creator, p.Name, &bus.Seg{
			PacketizedData: p.Packet,
			Published:      notif.Metadata.Published,
		})
	}
	return nil
}

// AddPlaybackSegment packetizes a segment for WebRTC and publishes it on
// the bus, taking its turn (tn) in the stream's publication order once
// the packetizing is done.
func (ss *StreamSession) AddPlaybackSegment(ctx context.Context, spseg *placestream.Segment, rendition string, seg *bus.Seg, tn *turn) error {
	ss.Go(ctx, func() error {
		return ss.AddToWebRTC(ctx, spseg, rendition, seg, tn)
	})
	return nil
}

func (ss *StreamSession) AddToWebRTC(ctx context.Context, spseg *placestream.Segment, rendition string, seg *bus.Seg, tn *turn) error {
	defer tn.release()
	packet, err := media.Packetize(ctx, ss.cli, seg)
	if err != nil {
		return fmt.Errorf("failed to packetize segment: %w", err)
	}
	seg.PacketizedData = packet
	if !tn.wait(ctx) {
		log.Warn(ctx, "segment abandoned by later segments, not published", "rendition", rendition)
		return nil
	}
	ss.bus.PublishSegment(ctx, spseg.Creator, rendition, seg)
	if rendition != "source" {
		return nil
	}
	// The renditions the streamer sent inside the source segment play by
	// name, like the transcoder's (which leaves those names to them).
	for name, packet := range packet.Renditions() {
		ss.bus.PublishSegment(ctx, spseg.Creator, name, &bus.Seg{PacketizedData: packet, Published: seg.Published})
	}
	return nil
}

type XRPCClient interface {
	Do(ctx context.Context, method string, contentType string, path string, queryParams map[string]any, body any, out any) error
}

// GetClientByDID returns an XRPC client acting as the given user. If
// requiredScope values are passed, the user's sessions are scanned for one
// that was granted all of them; statedb.ErrNoSessionWithScope means the user
// declined those permissions everywhere they're logged in.
func (ss *StreamSession) GetClientByDID(did string, requiredScope ...string) (XRPCClient, error) {
	password, ok := ss.cli.DevAccountCreds[did]
	if ok {
		repo, err := ss.mod.GetRepoByHandleOrDID(did)
		if err != nil {
			return nil, fmt.Errorf("could not get repo by did: %w", err)
		}
		if repo == nil {
			return nil, fmt.Errorf("repo not found for did: %s", did)
		}
		anonXRPCC := &xrpc.Client{
			Host:   repo.PDS,
			Client: &aqhttp.Client,
		}
		session, err := comatproto.ServerCreateSession(context.Background(), anonXRPCC, &comatproto.ServerCreateSession_Input{
			Identifier: repo.DID,
			Password:   password,
		})
		if err != nil {
			return nil, fmt.Errorf("could not create session: %w", err)
		}

		log.Warn(context.Background(), "created session for dev account", "did", repo.DID, "handle", repo.Handle, "pds", repo.PDS)

		return &xrpc.Client{
			Host:   repo.PDS,
			Client: &aqhttp.Client,
			Auth: &xrpc.AuthInfo{
				Did:        repo.DID,
				AccessJwt:  session.AccessJwt,
				RefreshJwt: session.RefreshJwt,
				Handle:     repo.Handle,
			},
		}, nil
	}
	var session *oatproxy.OAuthSession
	var err error
	if len(requiredScope) > 0 {
		session, err = ss.statefulDB.GetSessionByDIDWithScope(ss.repoDID, strings.Join(requiredScope, " "))
	} else {
		session, err = ss.statefulDB.GetSessionByDID(ss.repoDID)
	}
	if err != nil {
		return nil, fmt.Errorf("could not get OAuth session for repoDID: %w", err)
	}
	if session == nil {
		return nil, fmt.Errorf("no session found for repoDID: %s", ss.repoDID)
	}

	session, err = ss.op.RefreshIfNeeded(session)
	if err != nil {
		return nil, fmt.Errorf("could not refresh session for repoDID: %w", err)
	}

	client, err := ss.op.GetXrpcClient(session)
	if err != nil {
		return nil, fmt.Errorf("could not get xrpc client: %w", err)
	}

	return client, nil
}

type runningMultistream struct {
	cancel func()
	key    string
	pushID string
	url    string
}

func sanitizeMultistreamTargetURL(uri string) string {
	u, err := url.Parse(uri)
	if err != nil {
		return uri
	}
	u.Path = "/redacted"
	return u.String()
}

// multistreamTargets tracks a stream's active targets. They come from the
// streamer's personal space once a session of theirs has the grant, and from
// statedb until then.
type multistreamTargets struct {
	space      spaces.Client // nil: look for a session before the next read
	openAt     time.Time     // when to look for one though statedb has targets
	spaceUntil time.Time     // when space's access token runs out
	pds        string        // URL of the PDS that hosts the space
	inSpace    bool          // the space holds the targets, statedb none
	rev        string        // space repo revision that active was read at
	followed   bool          // the PDS tells this node when the space changes
	followAt   time.Time     // when to ask it to, again
	active     []placestream.MultistreamDefs_TargetView
}

// openPersonalSpace sets t.space to a client for the streamer's personal
// space, having moved their statedb targets into it. It stays nil when none
// of their sessions has the space grant.
func (ss *StreamSession) openPersonalSpace(ctx context.Context, t *multistreamTargets) error {
	session, err := ss.statefulDB.GetSpaceSession(ss.repoDID)
	if err != nil || session == nil {
		return err
	}
	session, err = ss.op.RefreshIfNeeded(session)
	if err != nil {
		return fmt.Errorf("could not refresh session for repoDID: %w", err)
	}
	if session == nil || session.UpstreamAccessTokenExp == nil {
		return nil
	}
	client, err := ss.op.GetXrpcClient(session)
	if err != nil {
		return fmt.Errorf("could not get xrpc client: %w", err)
	}
	if err := ss.statefulDB.MoveMultistreamTargets(ctx, client, ss.repoDID); err != nil {
		return err
	}
	t.space, t.spaceUntil, t.pds = client, *session.UpstreamAccessTokenExp, session.PDSUrl
	return nil
}

// followPersonalSpace has the PDS notify this node of changes to the space,
// which the node otherwise polls for. The PDS stops when the credential it
// answers with runs out, so the node asks again halfway there, and in a
// minute when refused.
func (ss *StreamSession) followPersonalSpace(ctx context.Context, t *multistreamTargets) {
	pds := &xrpc.Client{Host: t.pds, Client: &aqhttp.Client}
	until, err := spaces.Follow(ctx, t.space, pds, ss.repoDID, "https://"+ss.cli.ServerHost)
	if err != nil {
		log.Debug(ctx, "personal space will not notify this node", "error", err)
	}
	t.followed = err == nil
	t.followAt = time.Now().Add(max(time.Until(until)/2, time.Minute))
}

// refreshMultistreamTargets re-reads t.active, which keeps its last value
// when its store cannot be read: this node holds the multistream lease, so
// nobody else would drive the targets.
func (ss *StreamSession) refreshMultistreamTargets(ctx context.Context, t *multistreamTargets) {
	if t.space != nil && time.Until(t.spaceUntil) < 30*time.Second {
		t.space = nil
	}
	var legacy []placestream.MultistreamDefs_TargetView
	if t.space == nil && !t.inSpace {
		isTrue := true
		var err error
		legacy, err = ss.statefulDB.ListMultistreamTargets(ss.repoDID, 100, 0, &isTrue)
		if err != nil {
			log.Error(ctx, "failed to list multistream targets", "error", err)
			return
		}
		// Targets in statedb mean no space was found for them, so look again
		// only each minute. None may mean they have just moved: look at once.
		if len(legacy) > 0 && time.Now().Before(t.openAt) {
			t.active = legacy
			return
		}
		t.openAt = time.Now().Add(time.Minute)
	}
	if t.space == nil {
		if err := ss.openPersonalSpace(ctx, t); err != nil {
			log.Error(ctx, "failed to open the personal space", "error", err)
		}
		if t.space == nil {
			if !t.inSpace {
				t.active = legacy
			}
			return
		}
	}
	// Following starts before the read, so no change falls between the two.
	if time.Now().After(t.followAt) {
		ss.followPersonalSpace(ctx, t)
	}
	// The revision is read first, so a write between the two reads is read again.
	rev, err := spaces.LatestRev(ctx, t.space, ss.repoDID)
	if err == nil && (rev != t.rev || !t.inSpace) {
		var targets []placestream.MultistreamDefs_TargetView
		targets, err = spaces.ListMultistreamTargets(ctx, t.space, ss.repoDID)
		if err == nil {
			targets = slices.DeleteFunc(targets, func(target placestream.MultistreamDefs_TargetView) bool {
				return !target.Record.Val.(*placestream.MultistreamTarget).Active
			})
			// Another app can write to the space, so the limit is applied here too.
			t.active = targets[:min(len(targets), statedb.MAX_ACTIVE_MULTISTREAM_TARGETS)]
			t.rev, t.inSpace = rev, true
		}
	}
	if err != nil {
		log.Error(ctx, "failed to read multistream targets from the personal space", "error", err)
		t.space = nil
	}
}

// we're making an attempt here not to log (sensitive) stream keys, so we're
// referencing by atproto URI
func (ss *StreamSession) HandleMultistreamTargets(ctx context.Context) error {
	ctx = log.WithLogValues(ctx, "system", "multistreaming")
	// {target.Uri}:{rec.Url} -> runningMultistream
	// no concurrency issues, it's only used from this one loop
	running := map[string]*runningMultistream{}
	targets := &multistreamTargets{}
	// The node's notification endpoint publishes under the space's URI.
	changed := ss.bus.Subscribe(spaces.PersonalSpaceURI(ss.repoDID))
	defer ss.bus.Unsubscribe(spaces.PersonalSpaceURI(ss.repoDID), changed)
	// wait reports whether to go round again, false once ctx ends. A space
	// that notifies this node is still polled, as notifications can be lost.
	wait := func() bool {
		poll := 5 * time.Second
		if targets.followed {
			poll = time.Minute
		}
		select {
		case <-ctx.Done():
			return false
		case <-changed:
			// One read answers every notification that has queued up.
			for len(changed) > 0 {
				<-changed
			}
			return true
		case <-time.After(poll):
			return true
		}
	}
	for {
		ss.refreshMultistreamTargets(ctx, targets)
		currentRunning := map[string]bool{}
		for _, targetView := range targets.active {
			rec, ok := targetView.Record.Val.(*placestream.MultistreamTarget)
			if !ok {
				log.Error(ctx, "failed to convert multistream target to streamplace multistream target", "uri", targetView.Uri)
				continue
			}
			key := fmt.Sprintf("%s:%s", targetView.Uri, rec.Url)
			currentRunning[key] = true
			if running[key] != nil {
				continue
			}
			// The worker only stops with its context: nothing would restart
			// it, and this node holds the multistream lease. A target that
			// cannot start now is tried again on the next pass.
			uu, err := uuid.NewV7()
			if err != nil {
				log.Error(ctx, "failed to make a multistream push id", "error", err)
				continue
			}
			ctx := log.WithLogValues(ctx, "url", sanitizeMultistreamTargetURL(rec.Url), "pushID", uu.String())
			childCtx, childCancel := context.WithCancel(ctx)
			ss.Go(ctx, func() error {
				log.Log(ctx, "starting multistream target", "uri", targetView.Uri)
				err := ss.statefulDB.CreateMultistreamEvent(targetView.Uri, "starting multistream target", "pending")
				if err != nil {
					log.Error(ctx, "failed to create multistream event", "error", err)
				}
				return ss.StartMultistreamTarget(childCtx, &targetView)
			})
			running[key] = &runningMultistream{
				cancel: childCancel,
				key:    key,
				pushID: uu.String(),
				url:    sanitizeMultistreamTargetURL(rec.Url),
			}
		}
		for key := range running {
			if !currentRunning[key] {
				log.Log(ctx, "stopping multistream target", "url", sanitizeMultistreamTargetURL(running[key].url), "pushID", running[key].pushID)
				running[key].cancel()
				delete(running, key)
			}
		}
		if !wait() {
			return nil
		}
	}
}

func (ss *StreamSession) StartMultistreamTarget(ctx context.Context, targetView *placestream.MultistreamDefs_TargetView) error {
	for {
		// Under --isolated-ingest the crash-prone native egress pipeline runs in a
		// worker subprocess (a gst fault there can't take the node down); otherwise
		// it runs in-process. The on/off + status flow is identical either way.
		var err error
		if ss.cli.IsolatedIngest {
			err = ss.mm.RTMPPushIsolated(ctx, ss.repoDID, "source", targetView)
		} else {
			err = ss.mm.RTMPPush(ctx, ss.repoDID, "source", targetView)
		}
		if err != nil {
			log.Error(ctx, "failed to push to RTMP server", "error", err)
			err := ss.statefulDB.CreateMultistreamEvent(targetView.Uri, err.Error(), "error")
			if err != nil {
				log.Error(ctx, "failed to create multistream event", "error", err)
			}
		}
		if errors.Is(err, media.ErrNoH264Video) {
			// Retrying would reconnect to the target every few seconds only
			// to fail the same way; the next stream session tries again.
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second * 5):
			continue
		}
	}
}
