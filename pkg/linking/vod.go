package linking

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"strings"
)

type VODBootPayload struct {
	Manifest any
	Starter  *VODStarter
}

type VODStarter struct {
	Video VODStarterVideo  `json:"video"`
	Audio *VODStarterAudio `json:"audio,omitempty"`
}

type VODStarterVideo struct {
	Track string  `json:"track"`
	Key   *string `json:"key"`
	Rest  *string `json:"rest"`
}

type VODStarterAudio struct {
	Track string  `json:"track"`
	Data  *string `json:"data"`
}

// bodyTag opens the template's body; a video page's boot player goes right after it.
const bodyTag = "<body>"

type vodBootScripts struct {
	Boot   string `json:"boot"`
	Engine string `json:"engine"`
}

func (l *Linker) LoadVODBoot(frontend fs.FS) error {
	data, err := fs.ReadFile(frontend, "_expo/static/js/web/vod-boot.json")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("reading VOD boot scripts: %w", err)
	}
	var scripts vodBootScripts
	if err := json.Unmarshal(data, &scripts); err != nil {
		return fmt.Errorf("decoding VOD boot scripts: %w", err)
	}
	if scripts.Boot == "" || scripts.Engine == "" {
		return fmt.Errorf("VOD boot scripts missing boot or engine")
	}
	if strings.Contains(strings.ToLower(scripts.Boot), "</script") {
		return fmt.Errorf("VOD boot script contains closing script tag")
	}
	if !bytes.Contains(l.BaseHTML, []byte(bodyTag)) {
		return fmt.Errorf("frontend template has no %s for the VOD boot player", bodyTag)
	}
	l.vodBoot = &scripts
	return nil
}

func (l *Linker) HasVODBoot() bool { return l.vodBoot != nil }

// VODData renders a video's boot payload as the page's JSON data scripts;
// json.Marshal escapes <, > and & so the data can't close its script.
func VODData(payload *VODBootPayload) ([]byte, error) {
	manifest, err := json.Marshal(payload.Manifest)
	if err != nil {
		return nil, fmt.Errorf("encoding VOD manifest: %w", err)
	}
	var buf bytes.Buffer
	buf.WriteString(`<script id="sp-vod-manifest" type="application/json">`)
	buf.Write(manifest)
	buf.WriteString(`</script>`)
	if payload.Starter != nil {
		starter, err := json.Marshal(payload.Starter)
		if err != nil {
			return nil, fmt.Errorf("encoding VOD starter: %w", err)
		}
		buf.WriteString(`<script id="sp-vod-starter" type="application/json">`)
		buf.Write(starter)
		buf.WriteString(`</script>`)
	}
	return buf.Bytes(), nil
}

// InsertVODBoot puts the boot player, a video's data scripts and the boot
// script first in the page's body, outside #root, which React replaces.
// Keep in step with insertVODBoot in js/edge/src/handler.ts.
func (l *Linker) InsertVODBoot(page, data []byte) []byte {
	if l.vodBoot == nil {
		return page
	}
	at := bytes.Index(page, []byte(bodyTag)) + len(bodyTag)
	var out bytes.Buffer
	out.Grow(len(page) + len(data) + len(l.vodBoot.Boot) + 128)
	out.Write(page[:at])
	out.WriteString(`<div id="sp-vod-boot" data-engine="` + html.EscapeString(l.vodBoot.Engine) + `"><video playsinline></video></div>`)
	out.Write(data)
	out.WriteString("<script>" + l.vodBoot.Boot + "</script>")
	out.Write(page[at:])
	return out.Bytes()
}
