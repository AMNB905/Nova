package bd

import (
	"context"
	"encoding/base64"
	"net/http"
	"strings"

	"ammusic/internal/upstream"
)

// lyricsBase is the mlyric host, separate from the bd-api gateway (as in JS).
const lyricsBase = "http://mlyric.kuwo.cn/mobi.s"

type Lyrics struct {
	LRCX  string     `json:"lrcx"`
	LRC   string     `json:"lrc"`
	Lines []LrcxLine `json:"lines"`

	OriginalLrc      string `json:"originalLrc,omitempty"`
	TranslationLrc   string `json:"translationLrc,omitempty"`
	WordTimedLyrics  string `json:"wordTimedLyrics,omitempty"`
	WordTimingFormat string `json:"wordTimingFormat,omitempty"`
}

// lyrics returns the raw LRCX text, the tag-stripped LRC and the parsed word
// timings. It returns (nil, nil) for the 404-worthy cases exactly like the JS.
func (p *parser) lyrics(ctx context.Context, musicID float64, songName, artist string) (*Lyrics, error) {
	raw := "type=lyric&req=2&lrcx=1&rid=" + jsNum(musicID) +
		"&songname=" + encodeURIComponent(songName) +
		"&artist=" + encodeURIComponent(artist) +
		"&corp=kuwo&fromchannel=bodian"
	q := base64.StdEncoding.EncodeToString([]byte(raw))
	u := lyricsBase + "?f=bodian&q=" + q + "&uid=" + p.uid + "&token=" + p.token

	resp, err := p.svc.up.Do(ctx, upstream.Request{
		Method:  http.MethodGet,
		URL:     u,
		Headers: map[string]string{"User-Agent": "BoDianMusic/5.9.1"},
	})
	if err != nil {
		return nil, err
	}
	if resp.Status < 200 || resp.Status > 299 {
		return nil, nil
	}
	j, derr := decodeObj(resp.Body)
	if derr != nil {
		return nil, derr
	}
	if !codeIs(j, 200) {
		return nil, nil
	}
	content := asString(asObj(j["data"])["content"])
	if content == "" {
		return nil, nil
	}
	lrcx := decodeBase64Lenient(content)
	lrc, translationLrc := splitLrcxBilingual(lrcx)
	out := &Lyrics{
		LRCX:           lrcx,
		LRC:            lrc,
		Lines:          parseLrcx(lrcx),
		OriginalLrc:    lrc,
		TranslationLrc: translationLrc,
	}
	if krc := convertLrcxToKrc(lrcx); krc != "" {
		out.WordTimedLyrics = krc
		out.WordTimingFormat = "KRC"
	}
	return out, nil
}

// decodeBase64Lenient mirrors Buffer.from(s, "base64"), which ignores
// whitespace, accepts missing padding and URL-safe characters.
func decodeBase64Lenient(s string) string {
	s = strings.TrimSpace(s)
	s = strings.NewReplacer("\r", "", "\n", "", " ", "", "\t", "", "-", "+", "_", "/").Replace(s)
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return string(b)
	}
	if b, err := base64.RawStdEncoding.DecodeString(s); err == nil {
		return string(b)
	}
	clean := strings.Map(func(r rune) rune {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '+', r == '/', r == '=':
			return r
		}
		return -1
	}, s)
	for len(clean)%4 != 0 {
		clean += "="
	}
	if b, err := base64.StdEncoding.DecodeString(clean); err == nil {
		return string(b)
	}
	return ""
}
