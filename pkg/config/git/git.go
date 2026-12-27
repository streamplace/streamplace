package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"strings"
	"text/template"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/storer"
	"github.com/google/uuid"
)

func main() {
	err := makeGit()
	if err != nil {
		panic(err)
	}
}

var tmpl = `package main

var Version = "%s"
var BuildTime = "%d"
var UUID = "%s"
`

var tmplJS = `
export const version = "%s";
export const buildTime = "%d";
export const uuid = "%s";
`

func releasePDS() string {
	if v := os.Getenv("SP_RELEASE_PDS"); v != "" {
		return strings.TrimRight(v, "/")
	}
	return "https://streamplace.com"
}

func releaseDID() string {
	if v := os.Getenv("SP_RELEASE_DID"); v != "" {
		return v
	}
	return "did:plc:rbvrr34edl5ddpuwcubjiost"
}

func fetchReleaseBlobURLs(version string) (map[string]string, error) {
	pds := releasePDS()
	did := releaseDID()
	getRec := func(repo, col, rkey string, dst any) error {
		q := url.Values{}
		q.Set("repo", repo)
		q.Set("collection", col)
		q.Set("rkey", rkey)
		resp, err := http.Get(fmt.Sprintf("%s/xrpc/com.atproto.repo.getRecord?%s", pds, q.Encode()))
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("getRecord %s/%s: HTTP %d", col, rkey, resp.StatusCode)
		}
		var env struct {
			Value json.RawMessage `json:"value"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
			return err
		}
		return json.Unmarshal(env.Value, dst)
	}

	var ver struct {
		Manifest struct {
			URI string `json:"uri"`
		} `json:"manifest"`
	}
	if err := getRec(did, "software.release.version", "streamplace:"+version, &ver); err != nil {
		return nil, err
	}
	parts := strings.Split(strings.TrimPrefix(ver.Manifest.URI, "at://"), "/")
	if len(parts) != 3 {
		return nil, fmt.Errorf("invalid manifest URI: %s", ver.Manifest.URI)
	}
	var mani struct {
		Artifacts []struct {
			Type     string `json:"$type"`
			FileName string `json:"fileName"`
			URL      string `json:"url"`
			Blob     *struct {
				Ref struct {
					Link string `json:"$link"`
				} `json:"ref"`
			} `json:"blob"`
		} `json:"artifacts"`
	}
	if err := getRec(parts[0], parts[1], parts[2], &mani); err != nil {
		return nil, err
	}
	urls := map[string]string{}
	for _, art := range mani.Artifacts {
		if art.Type == "software.release.defs#blobArtifact" && art.Blob != nil && art.Blob.Ref.Link != "" {
			q := url.Values{}
			q.Set("did", parts[0])
			q.Set("cid", art.Blob.Ref.Link)
			urls[art.FileName] = fmt.Sprintf("%s/xrpc/com.atproto.sync.getBlob?%s", pds, q.Encode())
		} else if art.Type == "software.release.defs#httpArtifact" && art.URL != "" {
			urls[art.FileName] = art.URL
		}
	}
	return urls, nil
}

func makeGit() error {
	output := flag.String("o", "", "file to output to")
	version := flag.Bool("v", false, "just print version")
	env := flag.Bool("env", false, "print a bunch of useful environment variables")
	doBranch := flag.Bool("branch", false, "print branch")
	javascript := flag.Bool("js", false, "print code in javascript format")
	homebrew := flag.Bool("homebrew", false, "print homebrew formula")

	flag.Parse()

	// handle CF_PAGES environment fallback
	if os.Getenv("CF_PAGES") != "" && *javascript {
		out := `export const version = "unknown"; export const buildTime = 0; export const uuid = "00000000-0000-0000-0000-000000000000";`
		if *output != "" {
			if err := os.WriteFile(*output, []byte(out), 0644); err != nil {
				return err
			}
		} else {
			fmt.Print(out)
		}
		return nil
	}
	r, err := git.PlainOpenWithOptions(".", &git.PlainOpenOptions{DetectDotGit: true})
	if err != nil {
		return err
	}

	ref, err := r.Head()
	if err != nil {
		return err
	}
	c, err := r.CommitObject(ref.Hash())
	if err != nil {
		return err
	}

	ts := c.Author.When.Unix()
	rander := rand.New(rand.NewSource(ts))
	u, err := uuid.NewV7FromReader(rander)
	if err != nil {
		return err
	}
	g, err := PlainOpen(".")
	if err != nil {
		return err
	}
	desc, err := g.Describe(ref)
	if err != nil {
		return err
	}
	var out string
	if *version {
		out = desc
	} else if *doBranch {
		out = branch()
	} else if *env {
		StreamplaceBranch := branch()
		out = fmt.Sprintf("STREAMPLACE_BRANCH=%s\nSTREAMPLACE_VERSION=%s\n", StreamplaceBranch, desc)
	} else if *javascript {
		out = fmt.Sprintf(tmplJS, desc, ts, u)
	} else if *homebrew {
		bs := bytes.Buffer{}
		versionNoV := strings.TrimPrefix(desc, "v")
		darwinAmd64File := fmt.Sprintf("streamplace-%s-darwin-amd64.tar.gz", desc)
		darwinArm64File := fmt.Sprintf("streamplace-%s-darwin-arm64.tar.gz", desc)
		linuxAmd64File := fmt.Sprintf("streamplace-%s-linux-amd64.tar.gz", desc)
		linuxArm64File := fmt.Sprintf("streamplace-%s-linux-arm64.tar.gz", desc)

		urls, err := fetchReleaseBlobURLs(desc)
		if err != nil {
			return fmt.Errorf("failed to resolve ATProto release URLs for %s: %w", desc, err)
		}
		for _, f := range []string{darwinArm64File, darwinAmd64File, linuxArm64File, linuxAmd64File} {
			if urls[f] == "" {
				return fmt.Errorf("missing %s in published ATProto release %s", f, desc)
			}
		}

		err = homebrewTmpl.Execute(&bs, Homebrew{
			Version:        versionNoV,
			DarwinArm64:    getHash(darwinArm64File),
			DarwinArm64URL: urls[darwinArm64File],
			DarwinAmd64:    getHash(darwinAmd64File),
			DarwinAmd64URL: urls[darwinAmd64File],
			LinuxArm64:     getHash(linuxArm64File),
			LinuxArm64URL:  urls[linuxArm64File],
			LinuxAmd64:     getHash(linuxAmd64File),
			LinuxAmd64URL:  urls[linuxAmd64File],
		})
		if err != nil {
			return err
		}
		out = bs.String()
	} else {
		out = fmt.Sprintf(tmpl, desc, ts, u)
	}

	if *output != "" {
		if err := os.WriteFile(*output, []byte(out), 0644); err != nil {
			return err
		}
	} else {
		fmt.Print(out)
	}
	return nil
}

func getHash(fileName string) string {
	filePath := fmt.Sprintf("bin/%s", fileName)
	f, err := os.Open(filePath)
	if err != nil {
		panic(err)
	}
	defer f.Close()

	h := sha256.New()
	buf := make([]byte, 1024*1024)

	for {
		n, err := f.Read(buf)
		if n > 0 {
			if _, err := h.Write(buf[:n]); err != nil {
				panic(err)
			}
		}
		if err != nil {
			if err == io.EOF {
				break
			}
			panic(err)
		}
	}

	return fmt.Sprintf("%x", h.Sum(nil))
}

func branch() string {
	if tag := os.Getenv("CI_COMMIT_TAG"); tag != "" {
		return "latest"
	}
	if br := os.Getenv("CI_COMMIT_BRANCH"); br != "" {
		return strings.ReplaceAll(br, "/", "-")
	}
	if ref := os.Getenv("GITHUB_REF_NAME"); ref != "" {
		if os.Getenv("GITHUB_REF_TYPE") == "tag" {
			return "latest"
		}
		return strings.ReplaceAll(ref, "/", "-")
	}
	return "next"
}

// Git wraps Repository to add a tag map for Describe.
type Git struct {
	TagsMap map[plumbing.Hash]*plumbing.Reference
	*git.Repository
}

func PlainOpen(path string) (*Git, error) {
	r, err := git.PlainOpenWithOptions(path, &git.PlainOpenOptions{DetectDotGit: true})
	return &Git{
		make(map[plumbing.Hash]*plumbing.Reference),
		r,
	}, err
}

func (g *Git) getTagMap() error {
	tags, err := g.Tags()
	if err != nil {
		return err
	}

	return tags.ForEach(func(t *plumbing.Reference) error {
		h, err := g.ResolveRevision(plumbing.Revision(t.Name()))
		if err != nil {
			return err
		}
		g.TagsMap[*h] = t
		return nil
	})
}

func (g *Git) Describe(reference *plumbing.Reference) (string, error) {
	if os.Getenv("STREAMPLACE_VERSION_OVERRIDE") != "" {
		return os.Getenv("STREAMPLACE_VERSION_OVERRIDE"), nil
	}

	cIter, err := g.Log(&git.LogOptions{
		Order: git.LogOrderCommitterTime,
	})
	if err != nil {
		return "", err
	}

	if err := g.getTagMap(); err != nil {
		return "", err
	}

	var tag *plumbing.Reference
	var count int
	err = cIter.ForEach(func(c *object.Commit) error {
		t, ok := g.TagsMap[c.Hash]
		if ok {
			tag = t
			return storer.ErrStop
		}
		count++
		return nil
	})
	if err != nil {
		return "", err
	}
	head, err := g.Head()
	if err != nil {
		return "", err
	}
	if count == 0 && (os.Getenv("CI_COMMIT_TAG") != "" || os.Getenv("GITHUB_REF_TYPE") == "tag") {
		return fmt.Sprint(tag.Name().Short()), nil
	}
	return fmt.Sprintf("%s-%s",
		tag.Name().Short(),
		head.Hash().String()[0:8],
	), nil
}

type Homebrew struct {
	Version        string
	DarwinArm64    string
	DarwinArm64URL string
	DarwinAmd64    string
	DarwinAmd64URL string
	LinuxArm64     string
	LinuxArm64URL  string
	LinuxAmd64     string
	LinuxAmd64URL  string
}

var homebrewTmpl = template.Must(template.New("homebrew").Parse(`
class Streamplace < Formula
  desc "Live video for the AT Protocol. Solving video for everybody forever."
  homepage "https://stream.place"
  license "GPL-3.0-or-later"
  version "{{.Version}}"

  on_macos do
    if Hardware::CPU.arm?
      url "{{.DarwinArm64URL}}"
      sha256 "{{.DarwinArm64}}"
    end

    if Hardware::CPU.intel?
      url "{{.DarwinAmd64URL}}"
      sha256 "{{.DarwinAmd64}}"
    end
  end

  on_linux do
    if Hardware::CPU.arm? && Hardware::CPU.is_64_bit?
      url "{{.LinuxArm64URL}}"
      sha256 "{{.LinuxArm64}}"
    end

    if Hardware::CPU.intel?
      url "{{.LinuxAmd64URL}}"
      sha256 "{{.LinuxAmd64}}"
    end
  end

  def install
    bin.install "streamplace" => "streamplace"
  end
end
`))
