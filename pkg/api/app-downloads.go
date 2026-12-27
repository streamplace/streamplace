package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/julienschmidt/httprouter"
	apierrors "stream.place/streamplace/pkg/errors"
	"stream.place/streamplace/pkg/log"
)

var (
	re      = regexp.MustCompile(`^streamplace(-desktop)?-(v[0-9]+\.[0-9]+\.[0-9]+)(-[0-9a-f]+)?-([0-9a-z]+)-([0-9a-z]+)\.(?:([0-9a-f]+)\.)?(.+)$`)
	inputRe = regexp.MustCompile(`^streamplace(-desktop)?-([0-9a-z]+)-([0-9a-z]+)\.(.+)$`)
)

func queryReleasePDSReal(ctx context.Context, rawURL string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("PDS returned HTTP %d for %s", resp.StatusCode, rawURL)
	}
	return resp.Body, nil
}

var queryReleasePDS = queryReleasePDSReal

func (a *StreamplaceAPI) HandleAppDownload(ctx context.Context) httprouter.Handle {
	return func(w http.ResponseWriter, r *http.Request, params httprouter.Params) {
		log.Log(ctx, "app download request", "path", r.URL.Path)
		pathname := r.URL.Path
		parts := strings.Split(pathname, "/")
		if len(parts) < 4 {
			apierrors.WriteHTTPBadRequest(w, "usage: /dl/latest/streamplace-linux-arm64.tar.gz", nil)
			return
		}

		_, channel, file := parts[1], parts[2], parts[3]
		if channel == "" || file == "" {
			apierrors.WriteHTTPBadRequest(w, "usage: /dl/latest/streamplace-linux-arm64.tar.gz", nil)
			return
		}

		inputPieces := inputRe.FindStringSubmatch(file)
		if inputPieces == nil {
			apierrors.WriteHTTPBadRequest(w, fmt.Sprintf("could not parse filename %s", file), nil)
			return
		}

		inputDesktop, inputPlatform, inputArch, inputExt := inputPieces[1], inputPieces[2], inputPieces[3], inputPieces[4]
		project := "streamplace"
		if inputDesktop == "-desktop" {
			project = "streamplace-desktop"
		}

		files, err := a.getReleaseFiles(r.Context(), project, channel)
		if err != nil {
			apierrors.WriteHTTPBadRequest(w, fmt.Sprintf("could not resolve release for %s", file), err)
			return
		}

		var foundFile *ReleaseFile
		for _, f := range files {
			if f.Desktop == inputDesktop && f.Platform == inputPlatform && f.Architecture == inputArch && f.Extension == inputExt {
				foundFile = &f
				break
			}
		}

		if foundFile == nil {
			apierrors.WriteHTTPNotFound(w, fmt.Sprintf("could not find a file for desktop=%s platform=%s arch=%s ext=%s", inputDesktop, inputPlatform, inputArch, inputExt), nil)
			return
		}

		http.Redirect(w, r, foundFile.DownloadURL, http.StatusTemporaryRedirect)
	}
}

type ReleaseFile struct {
	DownloadURL  string
	Channel      string
	Filename     string
	Desktop      string
	Version      string
	Hash         string
	Platform     string
	Architecture string
	SHA1         string
	Extension    string
	Size         int
}

func (f ReleaseFile) FullVer() string {
	return f.Version + f.Hash
}

type atprotoRecordEnvelope struct {
	URI   string          `json:"uri"`
	CID   string          `json:"cid"`
	Value json.RawMessage `json:"value"`
}

type releaseChannelRecord struct {
	Version struct {
		URI string `json:"uri"`
		CID string `json:"cid"`
	} `json:"version"`
}

type releaseVersionRecord struct {
	Manifest struct {
		URI string `json:"uri"`
		CID string `json:"cid"`
	} `json:"manifest"`
}

type releaseManifestRecord struct {
	Artifacts []struct {
		Type     string `json:"$type"`
		FileName string `json:"fileName"`
		URL      string `json:"url"`
		Size     int    `json:"size"`
		Blob     *struct {
			Ref struct {
				Link string `json:"$link"`
			} `json:"ref"`
			Size int `json:"size"`
		} `json:"blob"`
	} `json:"artifacts"`
}

func parseAtURI(uri string) (did, collection, rkey string, err error) {
	trimmed := strings.TrimPrefix(uri, "at://")
	parts := strings.Split(trimmed, "/")
	if len(parts) != 3 {
		return "", "", "", fmt.Errorf("invalid AT-URI: %s", uri)
	}
	return parts[0], parts[1], parts[2], nil
}

func (a *StreamplaceAPI) fetchRecord(ctx context.Context, pds, repo, collection, rkey string, dst any) error {
	base := strings.TrimRight(pds, "/")
	q := url.Values{}
	q.Set("repo", repo)
	q.Set("collection", collection)
	q.Set("rkey", rkey)
	body, err := queryReleasePDS(ctx, fmt.Sprintf("%s/xrpc/com.atproto.repo.getRecord?%s", base, q.Encode()))
	if err != nil {
		return err
	}
	defer body.Close()
	var env atprotoRecordEnvelope
	if err := json.NewDecoder(body).Decode(&env); err != nil {
		return fmt.Errorf("failed to decode record %s/%s: %w", collection, rkey, err)
	}
	if err := json.Unmarshal(env.Value, dst); err != nil {
		return fmt.Errorf("failed to unmarshal record %s/%s: %w", collection, rkey, err)
	}
	return nil
}

// getReleaseFiles resolves a software.release channel -> version -> manifest on
// the configured ATProto PDS, falling back to legacy dot-separated channel keys.
func (a *StreamplaceAPI) getReleaseFiles(ctx context.Context, project, channel string) ([]ReleaseFile, error) {
	pds := strings.TrimRight(a.CLI.ReleasePDS, "/")
	did := a.CLI.ReleaseDID
	if pds == "" {
		pds = "https://streamplace.com"
	}
	if did == "" {
		did = "did:plc:rbvrr34edl5ddpuwcubjiost"
	}

	var ch releaseChannelRecord
	err := a.fetchRecord(ctx, pds, did, "software.release.channel", fmt.Sprintf("%s:%s", project, channel), &ch)
	if err != nil {
		// Fall back to legacy dot-separated channel rkeys published before the colon spec.
		if fallbackErr := a.fetchRecord(ctx, pds, did, "software.release.channel", fmt.Sprintf("%s.%s", project, channel), &ch); fallbackErr != nil {
			return nil, fmt.Errorf("failed to fetch channel %s:%s: %w", project, channel, err)
		}
	}

	vDid, vCol, vRkey, err := parseAtURI(ch.Version.URI)
	if err != nil {
		return nil, fmt.Errorf("invalid channel version URI: %w", err)
	}
	var ver releaseVersionRecord
	if err := a.fetchRecord(ctx, pds, vDid, vCol, vRkey, &ver); err != nil {
		return nil, fmt.Errorf("failed to fetch version %s: %w", ch.Version.URI, err)
	}

	mDid, mCol, mRkey, err := parseAtURI(ver.Manifest.URI)
	if err != nil {
		return nil, fmt.Errorf("invalid version manifest URI: %w", err)
	}
	var mani releaseManifestRecord
	if err := a.fetchRecord(ctx, pds, mDid, mCol, mRkey, &mani); err != nil {
		return nil, fmt.Errorf("failed to fetch manifest %s: %w", ver.Manifest.URI, err)
	}

	out := []ReleaseFile{}
	for _, art := range mani.Artifacts {
		var dlURL string
		var size int
		switch art.Type {
		case "software.release.defs#blobArtifact":
			if art.Blob == nil || art.Blob.Ref.Link == "" {
				continue
			}
			q := url.Values{}
			q.Set("did", mDid)
			q.Set("cid", art.Blob.Ref.Link)
			dlURL = fmt.Sprintf("%s/xrpc/com.atproto.sync.getBlob?%s", pds, q.Encode())
			size = art.Blob.Size
		case "software.release.defs#httpArtifact":
			if art.URL == "" {
				continue
			}
			dlURL = art.URL
			size = art.Size
		default:
			continue
		}

		pieces := re.FindStringSubmatch(art.FileName)
		if pieces == nil {
			continue
		}
		desktop, v, hash, platform, arch, sha1, ext := pieces[1], pieces[2], pieces[3], pieces[4], pieces[5], pieces[6], pieces[7]
		out = append(out, ReleaseFile{
			DownloadURL:  dlURL,
			Channel:      channel,
			Filename:     art.FileName,
			Desktop:      desktop,
			Version:      v,
			Hash:         hash,
			Platform:     platform,
			Architecture: arch,
			SHA1:         sha1,
			Extension:    ext,
			Size:         size,
		})
	}
	return out, nil
}
