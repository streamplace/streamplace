package director

import (
	"context"
	"sync"

	"github.com/streamplace/oatproxy/pkg/oatproxy"
	"golang.org/x/sync/errgroup"
	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/bus"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/localdb"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/replication"
	"stream.place/streamplace/pkg/statedb"
	"stream.place/streamplace/pkg/transcode"
	"stream.place/streamplace/pkg/vod"
)

// director is responsible for managing the lifecycle of a stream, making business
// logic decisions about when to do things like
// - size of the in-memory segment cache
// - transcoding
// - thumbnail generation

type Director struct {
	mm               *media.MediaManager
	mod              model.Model
	cli              *config.CLI
	bus              *bus.Bus
	streamSessions   map[string]*StreamSession
	streamSessionsMu sync.Mutex
	op               *oatproxy.OATProxy
	statefulDB       *statedb.StatefulDB
	replicator       replication.Replicator
	localDB          localdb.LocalDB
	atsync           *atproto.ATProtoSynchronizer
	vodStore         blob.Store
	recordings       *vod.Recordings
	transcodeEngine  transcode.Engine
}

// SetRecordings gives the director somewhere to keep recordings of streams, and
// the track records of them.
func (d *Director) SetRecordings(r *vod.Recordings) {
	d.recordings, d.vodStore = r, r.Store
}

// SetTranscodeEngine installs the unified live transcoding engine used by
// sessions holding the transcode role (e.g. local GStreamer or remote MoQ).
func (d *Director) SetTranscodeEngine(e transcode.Engine) {
	d.transcodeEngine = e
}

func NewDirector(mm *media.MediaManager, mod model.Model, cli *config.CLI, bus *bus.Bus, op *oatproxy.OATProxy, statefulDB *statedb.StatefulDB, replicator replication.Replicator, ldb localdb.LocalDB, atsync *atproto.ATProtoSynchronizer) *Director {
	return &Director{
		mm:               mm,
		mod:              mod,
		cli:              cli,
		bus:              bus,
		streamSessions:   make(map[string]*StreamSession),
		streamSessionsMu: sync.Mutex{},
		op:               op,
		statefulDB:       statefulDB,
		replicator:       replicator,
		localDB:          ldb,
		atsync:           atsync,
	}
}

// CutoverLiveRecording completes the current object of streamer's live
// recording, if this node is recording it, so the recording is finalize-able
// at once: the atsync.LivestreamEnded hook. A node that ingests the stream
// sees its next segment unpublished and cuts over on its own; a node a peer
// pushes to gets no unpublished segments (they are not pushed), and would
// otherwise hold its last object open until the session timed out.
func (d *Director) CutoverLiveRecording(ctx context.Context, streamer string) {
	d.streamSessionsMu.Lock()
	ss := d.streamSessions[streamer]
	d.streamSessionsMu.Unlock()
	if ss != nil {
		ss.s3Cutover(ctx)
	}
}

// FlushLiveRecording completes the current object of streamer's recording, if
// this node is making it, and publishes the tracks it extends.
func (d *Director) FlushLiveRecording(ctx context.Context, streamer string) error {
	d.streamSessionsMu.Lock()
	ss := d.streamSessions[streamer]
	d.streamSessionsMu.Unlock()
	if ss == nil {
		return nil
	}
	return ss.flushRecording(ctx)
}

func (d *Director) Start(ctx context.Context) error {
	newSeg := d.mm.NewSegment()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		return d.sweepRecordingsLoop(ctx)
	})
	for {
		select {
		case <-ctx.Done():
			cancel()
			return g.Wait()
		case not := <-newSeg:
			d.streamSessionsMu.Lock()
			ss, ok := d.streamSessions[not.Segment.RepoDID]
			if !ok {
				ss = &StreamSession{
					lp:          nil,
					repoDID:     not.Segment.RepoDID,
					mm:          d.mm,
					mod:         d.mod,
					cli:         d.cli,
					bus:         d.bus,
					segmentChan: make(chan struct{}),
					sourceLane:  newLane(),
					renditions:  newLane(),
					op:          d.op,
					packets:     make([]bus.PacketizedSegment, 0),
					started:     make(chan struct{}),
					statefulDB:  d.statefulDB,
					replicator:  d.replicator,
					// Initialize notification channels (buffered size 1 for coalescing)
					statusUpdateChan:     make(chan struct{}, 1),
					originUpdateChan:     make(chan struct{}, 1),
					livestreamUpdateChan: make(chan struct{}, 1),
					viewCountUpdateChan:  make(chan struct{}, 1),
					localDB:              d.localDB,
					atsync:               d.atsync,
					vodStore:             d.vodStore,
					recordings:           d.recordings,
					transcodeEngine:      d.transcodeEngine,
				}
				d.streamSessions[not.Segment.RepoDID] = ss
				g.Go(func() error {
					err := ss.Start(ctx, not)
					if err != nil {
						log.Error(ctx, "could not start stream session", "error", err)
					}
					d.streamSessionsMu.Lock()
					delete(d.streamSessions, not.Segment.RepoDID)
					d.streamSessionsMu.Unlock()
					return nil
				})
			}
			d.streamSessionsMu.Unlock()

			err := ss.NewSegment(ctx, not)
			if err != nil {
				log.Error(ctx, "could not add segment to stream session", "error", err)
			}
		}
	}
}
