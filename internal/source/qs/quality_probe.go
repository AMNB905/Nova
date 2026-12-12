package qs

import (
	"context"
	"strings"

	"ammusic/internal/deps"
	"ammusic/internal/quality"
)

func init() { quality.Register("qs", probeQuality) }

func probeQuality(ctx context.Context, d *deps.Deps, id string) (quality.Song, []quality.Tier, error) {
	if !trackIDRe.MatchString(id) {
		return quality.Song{Source: "qs", ID: id}, nil, errText("id 必须是 10 位以上数字")
	}
	c := newClient(d)
	j, err := c.getTrack(ctx, id)
	if err != nil {
		return quality.Song{Source: "qs", ID: id}, nil, err
	}
	model, err := resolveVideoModel(j)
	if err != nil {
		return quality.Song{Source: "qs", ID: id}, nil, err
	}
	song := quality.Song{Source: "qs", ID: id}
	track := asMap(j["track"])
	if track == nil {
		track = asMap(j["track_info"])
	}
	if track != nil {
		song.Name = jsonValueString(track["name"])
		song.Album = jsonValueString(nested(track, "album", "name"))
		song.DurationSec = int(asInt(track["duration"]) / 1000)
	}
	if song.DurationSec <= 0 && model.trackDurationMs > 0 {
		song.DurationSec = int(model.trackDurationMs / 1000)
	}
	artists := make([]string, 0, 3)
	for _, a := range asSlice(track["artist"]) {
		if am := asMap(a); am != nil {
			if n := jsonValueString(am["name"]); n != "" {
				artists = append(artists, n)
			}
		}
	}
	if len(artists) == 0 {
		for _, a := range asSlice(track["artists"]) {
			if am := asMap(a); am != nil {
				if n := jsonValueString(am["name"]); n != "" {
					artists = append(artists, n)
				}
			}
		}
	}
	song.Artist = strings.Join(artists, " / ")

	tierByQuality := map[string]quality.Tier{}
	for _, v := range model.list {
		entry := asMap(v)
		if entry == nil {
			continue
		}
		native := entryQuality(entry)
		rawURL := jsonValueString(entry["main_url"])
		if native == "" || rawURL == "" {
			continue
		}
		meta := entryMeta(entry, model)
		canonical := qsCanonical(native)
		if canonical == "" {
			continue
		}
		cdn := quality.ProbeCDN(ctx, d.RawHTTP, rawURL, "https://music.douyin.com/")
		if !cdn.OK {
			continue
		}
		eff := quality.EffectiveBPS(cdn.Total, int64(song.DurationSec))
		if eff == 0 {
			if vm := asMap(entry["video_meta"]); vm != nil {
				eff = asInt(vm["bitrate"]) * 1000
			}
		}
		ext := "mp3"
		switch {
		case strings.Contains(strings.ToLower(entryCodec(entry)), "flac"):
			ext = "flac"
		case strings.Contains(strings.ToLower(entryCodec(entry)), "aac"),
			strings.Contains(strings.ToLower(entryCodec(entry)), "m4a"):
			ext = "m4a"
		}
		if measured := quality.Classify(ext, eff); measured != "" && canonical != "spatial" {
			canonical = measured
		}
		t := quality.Tier{
			Quality: canonical, Label: canonicalLabel(canonical), Ext: ext,
			Playable: true, Available: !meta.preview, Trial: meta.preview,
			Bitrate: eff, Size: cdn.Total, Native: native,
		}
		if canonical == "spatial" {
			t.Label = qsLabel(native)
		}
		switch {
		case meta.preview:
			t.Note = "只能取到试听片段"
		case cdn.Total == 0:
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

	out := make([]quality.Tier, 0, 6)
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

func qsCanonical(native string) string {
	switch strings.ToLower(native) {
	case "hi_res":
		return "hires"
	case "lossless":
		return "flac"
	case "highest", "higher":
		return "320"
	case "medium":
		return "128"
	case "spatial":
		return "spatial"
	default:
		return ""
	}
}

func qsLabel(native string) string {
	switch strings.ToLower(native) {
	case "hi_res":
		return "超清"
	case "lossless":
		return "无损"
	case "spatial":
		return "空间音频"
	case "highest", "higher":
		return "高品"
	case "medium":
		return "标准"
	default:
		return native
	}
}

func canonicalLabel(q string) string {
	switch q {
	case "hires":
		return "超清"
	case "flac":
		return "无损"
	case "320":
		return "高品"
	case "128":
		return "标准"
	case "aac":
		return "流畅"
	default:
		return q
	}
}

type errText string

func (e errText) Error() string { return string(e) }
