package wy

import (
	"context"
	"net/url"
	"strings"
	"sync"

	"ammusic/internal/cookie"
	"ammusic/internal/deps"
	"ammusic/internal/quality"
)

func init() { quality.Register("wy", probeQuality) }

type wyLevelSpec struct {
	level   string
	quality string
	label   string
	ext     string
	floor   int64
}

// Requesting four levels is deliberate: the eapi response carries the real
// final bitrate after VIP/rights downgrades, so we classify what came back
// rather than trusting the requested level.
var wyProbeLevels = []wyLevelSpec{
	{"hires", "hires", "超清", "flac", 1_200_000},
	{"lossless", "flac", "无损", "flac", 500_000},
	{"exhigh", "320", "高品", "mp3", 240_000},
	{"standard", "128", "标准", "mp3", 96_000},
}

func probeQuality(ctx context.Context, d *deps.Deps, id string) (quality.Song, []quality.Tier, error) {
	rawCookie := ""
	if d.Cookies != nil {
		rawCookie = d.Cookies.Get(ctx, cookie.WY)
	}
	cl := newClient(ctx, d, rawCookie)
	detail, err := cl.songDetail(id)
	if err != nil {
		return quality.Song{Source: "wy", ID: id}, nil, err
	}
	song := quality.Song{Source: "wy", ID: id}
	songs := lget(detail, "songs")
	if len(songs) > 0 {
		if obj, ok := songs[0].(map[string]any); ok {
			song.Name = sget(obj, "name")
			song.Album = sget(mget(obj, "al"), "name")
			song.Cover = forceHTTPS(sget(mget(obj, "al"), "picUrl"))
			names := []string{}
			for _, a := range lget(obj, "ar") {
				if am, ok := a.(map[string]any); ok {
					if n := sget(am, "name"); n != "" {
						names = append(names, n)
					}
				}
			}
			song.Artist = strings.Join(names, " / ")
			ms := iget(obj, "dt")
			if ms == 0 {
				ms = iget(obj, "duration")
			}
			if ms > 1000 {
				song.DurationSec = int(ms / 1000)
			} else {
				song.DurationSec = int(ms)
			}
		}
	}
	if song.DurationSec <= 0 {
		song.DurationSec = 0
	}

	type levelResult struct {
		spec  wyLevelSpec
		url   string
		br    int64
		size  int64
		trial bool
	}
	results := make([]levelResult, len(wyProbeLevels))
	var wg sync.WaitGroup
	for i, spec := range wyProbeLevels {
		wg.Add(1)
		go func(i int, spec wyLevelSpec) {
			defer wg.Done()
			r := levelResult{spec: spec}
			raw, err := cl.musicURL(id, spec.level)
			if err != nil {
				return
			}
			for _, it := range lget(raw, "data") {
				item, ok := it.(map[string]any)
				if !ok || sget(item, "url") == "" {
					continue
				}
				r.url = forceHTTPS(sget(item, "url"))
				r.br = iget(item, "br")
				r.size = iget(item, "size")
				r.trial = item["freeTrialInfo"] != nil
				break
			}
			results[i] = r
		}(i, spec)
	}
	wg.Wait()

	tierByQuality := map[string]quality.Tier{}
	for _, r := range results {
		if r.url == "" {
			continue
		}
		cdn := quality.ProbeCDN(ctx, d.RawHTTP, r.url, "https://music.163.com/")
		if !cdn.OK {
			continue
		}
		eff := quality.EffectiveBPS(r.size, int64(song.DurationSec))
		if eff == 0 {
			eff = r.br
		}
		ext := extFromAudioURL(r.url)
		if ext == "" {
			ext = r.spec.ext
		}
		canonical := quality.Classify(ext, eff)
		if canonical == "" {
			canonical = r.spec.quality
		}
		full := !r.trial && (eff == 0 || eff >= floorForCanonical(canonical))
		if canonical == "hires" && eff < 1_200_000 {
			full = false
		}
		if canonical == "flac" && eff < 500_000 {
			full = false
		}
		t := quality.Tier{
			Quality:   canonical,
			Label:     labelForCanonical(canonical),
			Ext:       ext,
			Available: full,
			Playable:  true,
			Trial:     !full,
			Bitrate:   eff,
			Size:      cdn.Total,
			Native:    r.spec.level,
		}
		if cdn.Total == 0 && r.size > 0 {
			t.Size = r.size
		}
		switch {
		case r.trial:
			t.Note = "只能取到试听片段"
		case !full:
			t.Note = "上游把该档降级成了更低码率"
		case t.Size == 0:
			t.Note = "已连通，但上游未给文件大小，无法判断是否试听"
		default:
			t.Note = "完整音轨"
		}
		if old, ok := tierByQuality[canonical]; ok {
			if old.Available && !t.Available {
				continue
			}
			if old.Available == t.Available && old.Bitrate >= t.Bitrate {
				continue
			}
		}
		tierByQuality[canonical] = t
	}

	out := make([]quality.Tier, 0, len(tierByQuality)+2)
	specs := append([]wyLevelSpec{}, wyProbeLevels...)
	specs = append(specs, wyLevelSpec{level: "standard", quality: "aac", label: "流畅", ext: "m4a"})
	for _, spec := range specs {
		if t, ok := tierByQuality[spec.quality]; ok {
			out = append(out, t)
			delete(tierByQuality, spec.quality)
		} else {
			out = append(out, quality.Tier{
				Quality: spec.quality, Label: spec.label, Ext: spec.ext,
				Note: "上游未返回该档播放地址（可能无版权或账号无权限）",
			})
		}
	}
	for _, t := range tierByQuality {
		out = append(out, t)
	}
	return song, out, nil
}

func floorForCanonical(q string) int64 {
	switch q {
	case "hires":
		return 1_200_000
	case "flac":
		return 500_000
	case "320":
		return 240_000
	case "128":
		return 96_000
	default:
		return 48_000
	}
}

func labelForCanonical(q string) string {
	switch q {
	case "hires":
		return "超清"
	case "flac":
		return "无损"
	case "320":
		return "高品"
	case "128":
		return "标准"
	default:
		return "流畅"
	}
}

func extFromAudioURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	p := strings.ToLower(u.Path)
	switch {
	case strings.HasSuffix(p, ".flac"):
		return "flac"
	case strings.HasSuffix(p, ".mp3"):
		return "mp3"
	case strings.HasSuffix(p, ".m4a"), strings.HasSuffix(p, ".aac"):
		return "m4a"
	}
	return ""
}
