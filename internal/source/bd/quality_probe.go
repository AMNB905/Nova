package bd

import (
	"context"
	"strconv"
	"strings"
	"sync"

	"ammusic/internal/deps"
	"ammusic/internal/quality"
)

func init() { quality.Register("bd", probeQuality) }

func probeQuality(ctx context.Context, d *deps.Deps, id string) (quality.Song, []quality.Tier, error) {
	musicID, err := strconv.ParseFloat(strings.TrimSpace(id), 64)
	if err != nil || musicID <= 0 {
		return quality.Song{Source: "bd", ID: id}, nil, errText("musicId 必须是数字")
	}
	svc := newService(d)
	creds := svc.creds.Creds()
	if creds == nil {
		return quality.Song{Source: "bd", ID: id}, nil, errText(msgCredMissing)
	}
	p := newParser(svc, creds)
	info, err := p.musicInfo(ctx, musicID)
	if err != nil {
		return quality.Song{Source: "bd", ID: id}, nil, err
	}
	song := quality.Song{
		Source: "bd", ID: id,
		Name: asString(info.Name), Artist: asString(info.Artist),
		Album: asString(info.Album), Cover: asString(info.Cover),
	}
	if n, ok := jsonNumber(info.DurationSec); ok && n > 0 {
		song.DurationSec = int(n)
	}

	type attempt struct {
		format string
		br     string
	}
	attempts := make([]attempt, 0, len(info.Qualities)+3)
	seen := map[string]bool{}
	for _, q := range info.Qualities {
		format := strings.ToLower(asString(q.Format))
		br := asString(q.Bitrate)
		if format == "" || br == "" {
			continue
		}
		key := format + "|" + br
		if seen[key] {
			continue
		}
		seen[key] = true
		attempts = append(attempts, attempt{format: format, br: br})
	}
	for _, a := range []attempt{
		{"zp", "20000"},
		{"mp3", "320kmp3"},
		{"mp3", "128kmp3"},
	} {
		key := a.format + "|" + a.br
		if !seen[key] {
			seen[key] = true
			attempts = append(attempts, a)
		}
	}

	type probeOut struct {
		link LinkSuccess
		cdn  quality.CDNResult
	}
	outs := make([]probeOut, len(attempts))
	var wg sync.WaitGroup
	for i, a := range attempts {
		wg.Add(1)
		go func(i int, a attempt) {
			defer wg.Done()
			var raw any
			var err error
			if a.format == "zp" || strings.Contains(a.format, "flac") || strings.Contains(a.format, "lossless") {
				raw, err = p.losslessURL(ctx, musicID, a.format, a.br)
			} else {
				raw, err = p.audioURL(ctx, musicID, a.format, a.br, "")
			}
			if err != nil || !linkOK(raw) {
				return
			}
			link, ok := raw.(LinkSuccess)
			if !ok {
				if lp, okp := raw.(*LinkSuccess); okp && lp != nil {
					link = *lp
				} else {
					return
				}
			}
			if strings.TrimSpace(link.URL) == "" {
				return
			}
			cdn := quality.ProbeCDN(ctx, d.RawHTTP, link.URL, "https://h5app.kuwo.cn/")
			outs[i] = probeOut{link: link, cdn: cdn}
		}(i, a)
	}
	wg.Wait()

	tierByQuality := map[string]quality.Tier{}
	for i, a := range attempts {
		o := outs[i]
		if !o.cdn.OK {
			continue
		}
		format := strings.ToLower(asString(o.link.Format))
		if format == "" {
			format = a.format
		}
		ext := "mp3"
		switch {
		case format == "zp" || strings.Contains(format, "flac"):
			ext = "flac"
		case strings.Contains(format, "aac"), strings.Contains(format, "m4a"):
			ext = "m4a"
		}
		dur := int64(song.DurationSec)
		if n, ok := jsonNumber(o.link.DurationSec); ok && n > 0 {
			dur = int64(n)
		}
		size := o.cdn.Total
		if size == 0 {
			if n, ok := jsonNumber(o.link.Size); ok && n > 0 {
				size = int64(n)
			}
		}
		eff := quality.EffectiveBPS(size, dur)
		if eff == 0 {
			if n, ok := jsonNumber(o.link.Bitrate); ok {
				eff = int64(n)
			}
		}
		if eff == 0 {
			eff = parseKbps(a.br)
		}
		canonical := quality.Classify(ext, eff)
		if canonical == "" {
			canonical = fallbackFromFormat(ext)
		}
		// A preview clip is shorter than the metadata duration; the byte-size
		// estimate also collapses, so either signal means "not full".
		short := false
		if n, ok := jsonNumber(o.link.DurationSec); ok && n > 0 && song.DurationSec > 0 &&
			int(n)+5 < song.DurationSec {
			short = true
		}
		t := quality.Tier{
			Quality: canonical, Label: labelForCanonical(canonical), Ext: ext,
			Playable: true, Available: !short, Trial: short,
			Bitrate: eff, Size: size, Native: a.format + "/" + a.br,
		}
		switch {
		case short:
			t.Note = "只能取到试听片段"
		case size == 0:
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

	out := make([]quality.Tier, 0, 5)
	for _, spec := range []struct{ quality, label, ext string }{
		{"hires", "超清", "flac"},
		{"flac", "无损", "flac"},
		{"320", "高品", "mp3"},
		{"128", "标准", "mp3"},
		{"aac", "流畅", "m4a"},
	} {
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

func parseKbps(br string) int64 {
	digits := strings.Builder{}
	for _, r := range br {
		if r >= '0' && r <= '9' {
			digits.WriteRune(r)
		}
	}
	if digits.Len() == 0 {
		return 0
	}
	n, _ := strconv.ParseInt(digits.String(), 10, 64)
	if n > 0 && n < 10_000 {
		return n * 1000
	}
	return n
}

func fallbackFromFormat(ext string) string {
	if ext == "flac" {
		return "flac"
	}
	return "128"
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

type errText string

func (e errText) Error() string { return string(e) }
