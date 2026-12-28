package records

import (
	"fmt"
	"io"

	glex "github.com/streamplace/glex/runtime"
	"stream.place/streamplace/pkg/captions"
	"stream.place/streamplace/pkg/captions/transcript"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/ingdasl"
	"stream.place/streamplace/pkg/spid"
)

// Record is a TAML record this package writes: a transcript or a chunk.
type Record interface {
	glex.Record
	MarshalCBOR(w io.Writer) error
}

// strongRef addresses rec at uri by the CID its DRISL encoding has, which is
// the CID the PDS gives the record.
func strongRef(uri string, rec Record) (comatproto.RepoStrongRef, error) {
	c, err := spid.GetCID(rec)
	if err != nil {
		return comatproto.RepoStrongRef{}, err
	}
	return comatproto.RepoStrongRef{LexiconTypeID: "com.atproto.repo.strongRef", Uri: uri, Cid: c.String()}, nil
}

func recordURI(repo, collection, rkey string) string {
	return fmt.Sprintf("at://%s/%s/%s", repo, collection, rkey)
}

func chunkRecord(transcriptURI string, c transcript.Compact, createdAt string) *ingdasl.TamlChunk {
	return &ingdasl.TamlChunk{
		LexiconTypeID: constants.TAML_CHUNK,
		Transcript:    transcriptURI,
		StartMs:       c.StartMs,
		Text:          c.Text,
		Timings:       c.Timings,
		TokenLengths:  c.TokenLengths,
		CreatedAt:     createdAt,
	}
}

// hostedMedia names the host's record for the recording and, when it has one,
// the record of its audio track.
func hostedMedia(record string, audio *comatproto.RepoStrongRef) ingdasl.TamlTranscript_Media {
	return ingdasl.TamlTranscript_Media{TamlTranscript_HostedMedia: &ingdasl.TamlTranscript_HostedMedia{
		LexiconTypeID: "ing.dasl.taml.transcript#hostedMedia",
		Record:        record,
		Audio:         audio,
	}}
}

// provenance says how a track's transcript was made. TAML has no method for
// captions that arrive with the media or in a file, so those leave it unset;
// their timings are only as fine as a caption cue.
func provenance(track captions.Track, nodeDID string, live bool) *ingdasl.TamlTranscript_Provenance {
	p := &ingdasl.TamlTranscript_Provenance{LexiconTypeID: "ing.dasl.taml.transcript#provenance"}
	str := func(s string) *string { return &s }
	switch track.Source {
	case captions.SourceAuto:
		p.Method, p.Alignment = str("automatic"), str("estimated")
		if track.Model != "" {
			p.Engine = str(track.Model)
		}
	case captions.SourceHuman:
		p.Method, p.Alignment, p.TimingGranularity = str("manual"), str("estimated"), str("sentence")
	default:
		p.Alignment, p.TimingGranularity = str("estimated"), str("sentence")
	}
	p.Producer = &ingdasl.TamlTranscript_Producer{LexiconTypeID: "ing.dasl.taml.transcript#producer", Name: "Streamplace"}
	if nodeDID != "" {
		p.Producer.Did = &nodeDID
	}
	if live {
		p.Live = &live
	}
	return p
}

// sourceOf reads a track's source back from a transcript: provenance.method
// where there is one, else what the media is (captions of a livestream came
// with it, captions of a video from a file).
func sourceOf(rec *ingdasl.TamlTranscript, mediaCollection string) captions.Source {
	if p := rec.Provenance; p != nil && p.Method != nil {
		switch *p.Method {
		case "automatic":
			return captions.SourceAuto
		case "manual", "corrected":
			return captions.SourceHuman
		}
	}
	if mediaCollection == constants.PLACE_STREAM_LIVESTREAM {
		return captions.SourceIngest
	}
	return captions.SourceImported
}
