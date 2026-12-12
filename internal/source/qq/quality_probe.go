package qq

import (
	"context"
	"strconv"
	"sync"

	"ammusic/internal/deps"
	"ammusic/internal/quality"
)

func init() { quality.Register("qq", probeQuality) }

type qqTierSpec struct {
	quality    string
	label      string
	ext        string
	candidates []string
	nominal    int64
}

// Candidate order follows handleQualities: lossless has several prefix aliases
// because AI00 is often absent on newer lossless masters.
// QQ prefixes: AI00 臻品母带, Q001 全景声 5.1, Q000 全景声 2.0, F000 无损,
// O801 超高品质(ogg), M800 320k, M500 128k, Cxxx AAC.
var qqProbeSpecs = []qqTierSpec{
	{"hires", "超清", "flac", []string{"AI00"}, 1_200_000},
	{"flac", "无损", "flac", []string{"F000", "A000"}, 500_000},
	{"320", "高品", "mp3", []string{"M800"}, 240_000},
	{"128", "标准", "mp3", []string{"M500"}, 96_000},
	{"aac", "流畅", "m4a", []string{"C400", "C320", "C200"}, 48_000},
	{"spatial", "空间音频", "flac", []string{"Q001", "Q000"}, 900_000},
}

func probeQuality(ctx context.Context, d *deps.Deps, mid string) (quality.Song, []quality.Tier, error) {
	s := &server{d: d}
	cookieStr := s.cookieText(ctx)
	song, err := s.fetchSongDetail(ctx, cookieStr, mid)
	if err != nil {
		return quality.Song{Source: "qq", ID: mid}, nil, err
	}
	urls, err := s.getAllQualityURLs(ctx, cookieStr, song)
	if err != nil {
		return quality.Song{
			Source: "qq", ID: mid, Name: song.Name, Artist: song.Artist,
			Album: song.Album, DurationSec: song.Duration, Cover: song.Cover,
		}, nil, err
	}

	out := make([]quality.Tier, len(qqProbeSpecs))
	var wg sync.WaitGroup
	for i, spec := range qqProbeSpecs {
		wg.Add(1)
		go func(i int, spec qqTierSpec) {
			defer wg.Done()
			out[i] = probeQQTier(ctx, d, urls, spec, song.Duration)
		}(i, spec)
	}
	wg.Wait()

	// A full FLAC also proves the 320/128 rungs are playable on this account,
	// but we only mark what was actually returned; the app uses Best for the
	// "play the highest" decision.
	return quality.Song{
		Source: "qq", ID: mid, Name: song.Name, Artist: song.Artist,
		Album: song.Album, DurationSec: song.Duration, Cover: song.Cover,
	}, out, nil
}

func probeQQTier(ctx context.Context, d *deps.Deps, urls map[string]string, spec qqTierSpec, durationSec int) quality.Tier {
	t := quality.Tier{Quality: spec.quality, Label: spec.label, Ext: spec.ext}
	var fallback *quality.Tier
	for _, cand := range spec.candidates {
		u := urls[cand]
		if u == "" {
			continue
		}
		cdn := quality.ProbeCDN(ctx, d.RawHTTP, u, "https://y.qq.com/")
		if !cdn.OK {
			continue
		}
		eff := quality.EffectiveBPS(cdn.Total, int64(durationSec))
		if eff == 0 {
			eff = spec.nominal
		}
		full := cdn.Total == 0 || eff >= spec.nominal*4/5
		// A full-length file that is simply encoded below the requested rung is
		// a downgrade, not a trial. Only a file whose size cannot even cover the
		// duration at the lowest usable bitrate is a preview.
		downgraded := !full && eff >= 96_000 &&
			(cdn.Total == 0 || int64(durationSec) == 0 || cdn.Total >= int64(durationSec)*80_000/8)
		item := quality.Tier{
			Quality: spec.quality, Label: spec.label, Ext: spec.ext,
			Playable:  true,
			Trial:     !full && !downgraded,
			Available: full,
			Bitrate:   eff,
			Size:      cdn.Total,
			Native:    cand,
		}
		if full {
			if cdn.Total == 0 {
				item.Note = "已连通，但上游未给文件大小，无法判断是否试听"
			} else {
				item.Note = "完整音轨"
			}
			return item
		}
		if downgraded {
			item.Note = "上游实际给的是 " + strconv.FormatInt(eff/1000, 10) + " kbps 完整音轨，不是该档"
		} else {
			item.Note = "只能取到试听片段"
		}
		if fallback == nil {
			cp := item
			fallback = &cp
		}
	}
	if fallback != nil {
		return *fallback
	}
	t.Note = "上游未返回该档播放地址（可能无版权或账号无权限）"
	return t
}
