package records

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/bluesky-social/indigo/xrpc"
	glex "github.com/streamplace/glex/runtime"
	"stream.place/streamplace/pkg/captions"
	"stream.place/streamplace/pkg/captions/transcript"
	"stream.place/streamplace/pkg/captions/webvtt"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/ingdasl"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/spid"
)

var (
	// ErrNotFound: the video is not one this node knows.
	ErrNotFound = errors.New("video not found")
	// ErrNotOwner: the caller is not the author of the video.
	ErrNotOwner = errors.New("only the video's author can import captions for it")
	// ErrInvalidCaptions: the request or the caption file is unusable.
	ErrInvalidCaptions = errors.New("invalid captions")
)

// maxWritesPerCommit is the most operations a PDS takes in one applyWrites.
const maxWritesPerCommit = 200

// ImportStore is the part of the index an Importer uses. model.Model satisfies
// it.
type ImportStore interface {
	GetVideoByURI(ctx context.Context, uri string) (*placestream.Video, error)
	GetMediaTrackByURI(ctx context.Context, uri string) (*model.MediaTrack, error)
	GetTamlTranscriptsByMedia(ctx context.Context, mediaURI string) ([]*model.TamlTranscript, error)
	Indexer
}

// ImportInput is a request to import a caption file.
type ImportInput struct {
	Video    string // AT URI of a place.stream.video
	Language string // BCP 47
	Format   string // vtt or srt
	Body     string
}

// ImportResult is what an import wrote.
type ImportResult struct {
	Transcript comatproto.RepoStrongRef
	URIs       []string // the chunks, then the transcript
}

// Importer turns an uploaded WebVTT or SRT file into a TAML transcript in the
// uploader's repo.
type Importer struct {
	Store    ImportStore
	Chunking transcript.ChunkOptions
	Now      func() time.Time // for tests
}

// Import writes a transcript of a caption file for one of the caller's videos,
// its chunks and the transcript record in one commit. When the caller already
// has a transcript of the video in that language, the new one is a version of
// it (derivedFrom); the earlier versions stay, as TAML keeps them.
//
// A VTT or SRT cue carries timing for the whole cue only, so each cue's words
// share its time evenly; see transcript.WordsFromCues.
func (im *Importer) Import(ctx context.Context, client XRPCClient, caller string, in ImportInput) (*ImportResult, error) {
	uri, err := syntax.ParseATURI(in.Video)
	if err != nil || uri.Collection().String() != constants.PLACE_STREAM_VIDEO || uri.RecordKey() == "" {
		return nil, fmt.Errorf("%w: video must be the AT URI of a place.stream.video", ErrInvalidCaptions)
	}
	if _, err := syntax.ParseLanguage(in.Language); err != nil {
		return nil, fmt.Errorf("%w: language %q is not a BCP 47 tag", ErrInvalidCaptions, in.Language)
	}
	video, err := im.Store.GetVideoByURI(ctx, in.Video)
	if err != nil {
		return nil, fmt.Errorf("get video: %w", err)
	}
	if video == nil {
		return nil, ErrNotFound
	}
	if uri.Authority().String() != caller {
		return nil, ErrNotOwner
	}
	cues, err := parseCues(in.Format, in.Body)
	if err != nil {
		return nil, err
	}
	chunks := transcript.ChunkAuthored(transcript.WordsFromCues(cues), im.Chunking)
	if len(chunks) == 0 {
		return nil, fmt.Errorf("%w: the file has no caption text", ErrInvalidCaptions)
	}
	if len(chunks)+1 > maxWritesPerCommit {
		return nil, fmt.Errorf("%w: the file needs %d records; maximum is %d", ErrInvalidCaptions, len(chunks)+1, maxWritesPerCommit)
	}
	media, err := im.videoMedia(ctx, in.Video, video)
	if err != nil {
		return nil, err
	}
	previous, err := im.latest(ctx, caller, in.Video, in.Language)
	if err != nil {
		return nil, err
	}

	now := time.Now()
	if im.Now != nil {
		now = im.Now()
	}
	created := now.UTC().Format("2006-01-02T15:04:05.000Z")
	tid := spid.TIDClock.Next().String()
	transcriptURI := recordURI(caller, constants.TAML_TRANSCRIPT, tid)
	rec := &ingdasl.TamlTranscript{
		LexiconTypeID: constants.TAML_TRANSCRIPT,
		Media:         media,
		Language:      in.Language,
		Provenance:    provenance(captions.Track{Source: captions.SourceImported}, "", false),
		DerivedFrom:   previous,
		CreatedAt:     created,
	}
	var writes []any
	var uris []string
	var chunkRecs []*ingdasl.TamlChunk
	for i, c := range chunks {
		rkey := fmt.Sprintf("%s-%d", tid, i+1)
		chunk := chunkRecord(transcriptURI, c, created)
		ref, err := strongRef(recordURI(caller, constants.TAML_CHUNK, rkey), chunk)
		if err != nil {
			return nil, err
		}
		rec.Chunks = append(rec.Chunks, ref)
		chunkRecs = append(chunkRecs, chunk)
		uris = append(uris, ref.Uri)
		writes = append(writes, applyWritesCreate{
			Type: "com.atproto.repo.applyWrites#create", Collection: constants.TAML_CHUNK,
			Rkey: rkey, Value: &glex.LexiconTypeDecoder{Val: chunk},
		})
	}
	ref, err := strongRef(transcriptURI, rec)
	if err != nil {
		return nil, err
	}
	uris = append(uris, transcriptURI)
	writes = append(writes, applyWritesCreate{
		Type: "com.atproto.repo.applyWrites#create", Collection: constants.TAML_TRANSCRIPT,
		Rkey: tid, Value: &glex.LexiconTypeDecoder{Val: rec},
	})
	body := applyWritesInput{Repo: caller, Writes: writes}
	var out struct {
		Results []struct {
			URI string `json:"uri"`
			CID string `json:"cid"`
		} `json:"results"`
	}
	if err := client.Do(ctx, xrpc.Procedure, "application/json", "com.atproto.repo.applyWrites", map[string]any{}, body, &out); err != nil {
		return nil, fmt.Errorf("applyWrites: %w", err)
	}
	// The transcript lists its chunks by the CIDs computed here.
	for i, r := range out.Results {
		if i < len(rec.Chunks) && r.CID != "" && r.CID != rec.Chunks[i].Cid {
			log.Error(ctx, "the PDS gave an imported chunk another CID", "uri", r.URI, "want", rec.Chunks[i].Cid, "got", r.CID)
		}
	}

	// The firehose brings the commit back to the index, but a request that has
	// just written captions should be able to read them straight away.
	for i, c := range chunkRecs {
		if err := im.Store.UpsertTamlChunk(ctx, *c, syntax.ATURI(uris[i])); err != nil {
			log.Warn(ctx, "failed to index imported transcript chunk", "uri", uris[i], "error", err)
		}
	}
	if err := im.Store.UpsertTamlTranscript(ctx, *rec, syntax.ATURI(transcriptURI)); err != nil {
		log.Warn(ctx, "failed to index imported transcript", "uri", transcriptURI, "error", err)
	}
	return &ImportResult{Transcript: ref, URIs: uris}, nil
}

// videoMedia names the video as the hosted media and pins its audio track.
// TAML has no pin kind yet for a track CID a host publishes, so it is a host
// pin holding that CID, or the track record's CID where the track shares its
// blob. A video without an indexed audio track record (a clip) is pinned by
// its own record's CID.
func (im *Importer) videoMedia(ctx context.Context, videoURI string, video *placestream.Video) (ingdasl.TamlTranscript_Media, error) {
	if src := video.Source.MediaDefs_SourceTracks; src != nil {
		for _, ref := range src.Tracks {
			track, err := im.Store.GetMediaTrackByURI(ctx, ref.Uri)
			if err != nil {
				return ingdasl.TamlTranscript_Media{}, fmt.Errorf("get media track: %w", err)
			}
			if track == nil {
				continue
			}
			info, err := track.Info()
			if err != nil {
				return ingdasl.TamlTranscript_Media{}, err
			}
			if info.MediaType != "audio" {
				continue
			}
			pin := track.Blob
			if info.TrackID != "" {
				pin = ref.Cid
			}
			audio := ref.Uri
			return hostedMedia(videoURI, &audio, hostPin(pin)), nil
		}
	}
	c, err := spid.GetCID(video)
	if err != nil {
		return ingdasl.TamlTranscript_Media{}, fmt.Errorf("get video cid: %w", err)
	}
	return hostedMedia(videoURI, nil, hostPin(c.String())), nil
}

// latest is the caller's current transcript of the media in the language, of
// any source: the one with the latest record key.
func (im *Importer) latest(ctx context.Context, caller, media, language string) (*comatproto.RepoStrongRef, error) {
	rows, err := im.Store.GetTamlTranscriptsByMedia(ctx, media)
	if err != nil {
		return nil, err
	}
	var latest *model.TamlTranscript
	for _, r := range rows {
		if r.RepoDID == caller && strings.EqualFold(r.Language, language) && (latest == nil || r.RKey > latest.RKey) {
			latest = r
		}
	}
	if latest == nil {
		return nil, nil
	}
	return &comatproto.RepoStrongRef{LexiconTypeID: "com.atproto.repo.strongRef", Uri: latest.URI, Cid: latest.CID}, nil
}

type applyWritesInput struct {
	Repo   string `json:"repo"`
	Writes []any  `json:"writes"`
}

type applyWritesCreate struct {
	Type       string `json:"$type"`
	Collection string `json:"collection"`
	Rkey       string `json:"rkey"`
	Value      any    `json:"value"`
}

// parseCues reads a caption file of the stated format into cues.
func parseCues(format, body string) ([]captions.TimedCue, error) {
	var parsed []webvtt.Cue
	var err error
	switch format {
	case "vtt":
		parsed, err = webvtt.ParseVTT([]byte(body))
	case "srt":
		parsed, err = webvtt.ParseSRT([]byte(body))
	default:
		return nil, fmt.Errorf("%w: format must be vtt or srt", ErrInvalidCaptions)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalidCaptions, err.Error())
	}
	cues := make([]captions.TimedCue, len(parsed))
	for i, c := range parsed {
		cues[i] = captions.TimedCue{ID: c.ID, Start: c.Start, End: c.End, Text: c.Text}
	}
	return cues, nil
}
