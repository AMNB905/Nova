package bd

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
)

// LinkSuccess / LinkError mirror the two shapes returned by audioUrl /
// losslessUrl in the JS library: a success object or {ok:false,code,msg}.
type LinkSuccess struct {
	OK          bool   `json:"ok"`
	URL         string `json:"url,omitempty"`
	Format      any    `json:"format,omitempty"`
	Bitrate     any    `json:"bitrate"`
	Size        any    `json:"size,omitempty"`
	DurationSec any    `json:"durationSec,omitempty"`
}

type LinkError struct {
	OK   bool   `json:"ok"`
	Code any    `json:"code,omitempty"`
	Msg  string `json:"msg,omitempty"`
}

func linkOK(v any) bool {
	switch x := v.(type) {
	case LinkSuccess:
		return x.OK
	case *LinkSuccess:
		return x != nil && x.OK
	}
	return false
}

// linkFrom maps the upstream audio object: url prefers audioHttpsUrl, bitrate is
// coerced with Number() (NaN becomes JSON null), the rest is passed through.
func linkFrom(data obj) LinkSuccess {
	out := LinkSuccess{OK: true}
	if v := firstTruthy(data["audioHttpsUrl"], data["audioUrl"], nil); v != nil {
		out.URL = asString(v)
	}
	if v, ok := data["format"]; ok {
		out.Format = v
	}
	out.Bitrate = jsNumberAny(data["bitrate"])
	if v, ok := data["size"]; ok {
		out.Size = v
	}
	if v, ok := data["duration"]; ok {
		out.DurationSec = v
	}
	return out
}

func codeIs(raw any, want float64) bool {
	m := asObj(raw)
	switch v := m["code"].(type) {
	case json.Number:
		f, err := v.Float64()
		return err == nil && f == want
	case float64:
		return v == want
	}
	return false
}

type InfoQuality struct {
	Level   any `json:"level"`
	Format  any `json:"format"`
	Bitrate any `json:"bitrate"`
	Size    any `json:"size,omitempty"`
}

type MusicInfo struct {
	ID          any           `json:"id,omitempty"`
	Name        any           `json:"name,omitempty"`
	Artist      any           `json:"artist,omitempty"`
	Album       any           `json:"album,omitempty"`
	Cover       any           `json:"cover,omitempty"`
	CoverSmall  any           `json:"coverSmall,omitempty"`
	DurationSec any           `json:"durationSec,omitempty"`
	ReleaseDate any           `json:"releaseDate,omitempty"`
	ArtistID    any           `json:"artistId,omitempty"`
	AlbumID     any           `json:"albumId,omitempty"`
	CheckRight  any           `json:"checkRight"`
	Qualities   []InfoQuality `json:"qualities"`

	nameText   string
	artistText string
}

// musicInfo is /api/info: LegacySong metadata, cover, InfoQuality list and play rights.
func (p *parser) musicInfo(ctx context.Context, musicID float64) (*MusicInfo, error) {
	j, err := p.bdGet(ctx, "service/music/info", [][2]string{{"musicId", jsNum(musicID)}})
	if err != nil {
		return nil, err
	}
	if !codeIs(j, 200) {
		return nil, fmt.Errorf("music/info code=%s %s", jsText(j["code"]), jsText(j["msg"]))
	}
	d := asObj(j["data"])
	info := &MusicInfo{Qualities: []InfoQuality{}}
	info.ID = d["id"]
	info.Name = d["name"]
	info.Artist = d["artist"]
	info.Album = d["album"]
	info.Cover = hdCoverURL(d["albumPic"])
	info.CoverSmall = coverURL(d["albumPic120"])
	info.DurationSec = d["duration"]
	info.ReleaseDate = d["releaseDate"]
	info.ArtistID = d["artistId"]
	info.AlbumID = d["albumId"]
	info.nameText = asString(d["name"])
	info.artistText = asString(d["artist"])

	// Play rights are best effort: failures leave checkRight null.
	if cr, cerr := p.bdGet(ctx, "play/music/v2/checkRight", [][2]string{
		{"musicId", jsNum(musicID)},
		{"freeSign", ""},
	}); cerr == nil {
		if cd := asObj(cr["data"]); cd != nil {
			info.CheckRight = cd["status"]
		}
	}

	audios := asArr(d["audios"])
	qs := make([]InfoQuality, 0, len(audios))
	for _, a := range audios {
		q := InfoQuality{}
		if am := asObj(a); am != nil {
			q.Level = am["level"]
			q.Format = am["format"]
			q.Bitrate = jsNumberAny(am["bitrate"])
			if v, ok := am["size"]; ok {
				q.Size = v
			}
		}
		qs = append(qs, q)
	}
	// Descending by bitrate; NaN entries compare as equal (JS sort semantics).
	sort.SliceStable(qs, func(i, j int) bool {
		a, aok := jsonNumber(qs[i].Bitrate)
		b, bok := jsonNumber(qs[j].Bitrate)
		if !aok || !bok {
			return false
		}
		return b < a
	})
	info.Qualities = qs
	return info, nil
}

type LegacySong struct {
	ID          any     `json:"id"`
	Name        any     `json:"name"`
	Artist      any     `json:"artist"`
	Album       any     `json:"album"`
	Cover       string  `json:"cover"`
	DurationSec float64 `json:"durationSec"`
	Subtitle    any     `json:"subtitle"`
	ArtistID    any     `json:"artistId,omitempty"`
	AlbumID     any     `json:"albumId,omitempty"`
	PayInfo     any     `json:"payInfo"`
}

func mapSong(s obj) LegacySong {
	out := LegacySong{
		ID:          jsNumberAny(s["id"]),
		Name:        firstTruthy(s["songName"], s["name"], ""),
		Artist:      firstTruthy(s["artist"], ""),
		Album:       firstTruthy(s["album"], ""),
		Cover:       bdArtworkURL(asString(s["albumPic"])),
		DurationSec: jsNumOr0(s["duration"]),
		Subtitle:    firstTruthy(s["subtitle"], ""),
	}
	if n, ok := jsonNumber(s["artistId"]); ok && n != 0 {
		out.ArtistID = n
	}
	if n, ok := jsonNumber(s["albumId"]); ok && n != 0 {
		out.AlbumID = n
	}
	if truthy(s["payInfo"]) {
		out.PayInfo = s["payInfo"]
	}
	return out
}

func (p *parser) searchSongs(ctx context.Context, keyword string, page, size float64) ([]LegacySong, error) {
	d, err := p.bdGet(ctx, "search/music/list", [][2]string{
		{"pn", jsNum(math.Max(0, page-1))},
		{"rn", jsNum(size)},
		{"keyword", keyword},
	})
	if err != nil {
		return nil, err
	}
	if !codeIs(d, 200) {
		return nil, fmt.Errorf("search code=%s %s", jsText(d["code"]), jsText(d["msg"]))
	}
	list := asArr(asObj(d["data"])["resultList"])
	out := make([]LegacySong, 0, len(list))
	for _, item := range list {
		if m := asObj(item); m != nil {
			out = append(out, mapSong(m))
		}
	}
	return out, nil
}

type Artist struct {
	ID         any     `json:"id"`
	Name       any     `json:"name"`
	Pic        string  `json:"pic"`
	SongCount  float64 `json:"songCount"`
	AlbumCount float64 `json:"albumCount"`
}

type ArtistResult struct {
	Total   float64  `json:"total"`
	Artists []Artist `json:"artists"`
}

func (p *parser) searchArtists(ctx context.Context, keyword string, page, size float64) (*ArtistResult, error) {
	d, err := p.bdGet(ctx, "search/artist/list", [][2]string{
		{"pn", jsNum(math.Max(0, page-1))},
		{"rn", jsNum(size)},
		{"keyword", keyword},
	})
	if err != nil {
		return nil, err
	}
	if !codeIs(d, 200) {
		return nil, fmt.Errorf("search code=%s %s", jsText(d["code"]), jsText(d["msg"]))
	}
	data := asObj(d["data"])
	list := asArr(data["resultList"])
	out := &ArtistResult{Total: jsNumOr0(data["total"]), Artists: make([]Artist, 0, len(list))}
	for _, item := range list {
		s := asObj(item)
		if s == nil {
			continue
		}
		out.Artists = append(out.Artists, Artist{
			ID:         jsNumberAny(s["artistId"]),
			Name:       firstTruthy(s["name"], ""),
			Pic:        bdArtworkURL(asString(s["pic"])),
			SongCount:  jsNumOr0(s["songNum"]),
			AlbumCount: jsNumOr0(s["albumNum"]),
		})
	}
	return out, nil
}

type Album struct {
	ID        any     `json:"id"`
	Name      any     `json:"name"`
	Pic       string  `json:"pic"`
	Artist    any     `json:"artist"`
	SongCount float64 `json:"songCount"`
	Showtime  any     `json:"showtime"`
}

type AlbumResult struct {
	Total  float64 `json:"total"`
	Albums []Album `json:"albums"`
}

func (p *parser) searchAlbums(ctx context.Context, keyword string, page, size float64) (*AlbumResult, error) {
	d, err := p.bdGet(ctx, "search/album/list", [][2]string{
		{"pn", jsNum(math.Max(0, page-1))},
		{"rn", jsNum(size)},
		{"keyword", keyword},
	})
	if err != nil {
		return nil, err
	}
	if !codeIs(d, 200) {
		return nil, fmt.Errorf("search code=%s %s", jsText(d["code"]), jsText(d["msg"]))
	}
	data := asObj(d["data"])
	list := asArr(data["resultList"])
	out := &AlbumResult{Total: jsNumOr0(data["total"]), Albums: make([]Album, 0, len(list))}
	for _, item := range list {
		s := asObj(item)
		if s == nil {
			continue
		}
		out.Albums = append(out.Albums, Album{
			ID:        jsNumberAny(firstTruthy(s["albumId"], s["id"], nil)),
			Name:      firstTruthy(s["name"], ""),
			Pic:       bdArtworkURL(asString(s["pic"])),
			Artist:    firstTruthy(s["artist"], ""),
			SongCount: jsNumOr0(s["musicCount"]),
			Showtime:  firstTruthy(s["showtime"], ""),
		})
	}
	return out, nil
}

type ParseLinks struct {
	MP3  any `json:"mp3_320"`
	FLAC any `json:"flac"`
}

type ParseResult struct {
	Info   *MusicInfo `json:"info"`
	Links  ParseLinks `json:"links"`
	Lyrics any        `json:"lyrics"`
}

type linkResult struct {
	v   any
	err error
}

// parse is /api/parse: metadata, 320k mp3, real FLAC (official gateway ff,
// playbasic zp fallback) and optional lyrics.
func (p *parser) parse(ctx context.Context, musicID float64, withLyrics bool) (*ParseResult, error) {
	info, err := p.musicInfo(ctx, musicID)
	if err != nil {
		return nil, err
	}
	bestCh := make(chan linkResult, 1)
	flacCh := make(chan linkResult, 1)
	lyrCh := make(chan any, 1)

	go func() {
		v, lerr := p.audioURL(ctx, musicID, "mp3", "320kmp3", "")
		bestCh <- linkResult{v, lerr}
	}()
	go func() {
		v, lerr := p.audioURL(ctx, musicID, "ff", "2000kflac", "")
		if lerr != nil {
			flacCh <- linkResult{nil, lerr}
			return
		}
		if linkOK(v) {
			flacCh <- linkResult{v, nil}
			return
		}
		// format=ff not available: fall back to the playbasic gateway.
		lv, lerr := p.losslessURL(ctx, musicID, "zp", "20000")
		flacCh <- linkResult{lv, lerr}
	}()
	if withLyrics {
		go func() {
			l, _ := p.lyrics(ctx, musicID, info.nameText, info.artistText)
			if l == nil {
				lyrCh <- nil
				return
			}
			lyrCh <- l
		}()
	} else {
		lyrCh <- nil
	}

	best := <-bestCh
	flac := <-flacCh
	lyr := <-lyrCh
	if best.err != nil {
		return nil, best.err
	}
	if flac.err != nil {
		return nil, flac.err
	}
	return &ParseResult{
		Info:   info,
		Links:  ParseLinks{MP3: best.v, FLAC: flac.v},
		Lyrics: lyr,
	}, nil
}
