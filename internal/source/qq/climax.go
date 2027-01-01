package qq

import (
	"net/http"
	"strconv"
	"strings"

	"ammusic/internal/climax"
	"ammusic/internal/httpx"
)

// handleClimax returns the song's chorus/climax interval.
//
// Sources of truth, in order:
//  1. Kugou's public climax metadata for the exact same recording (strict
//     title + artist set + duration match, no fuzzy matching);
//  2. repeated-block analysis of QQ's timed lyric when no exact match exists.
//
// GET /qq/api/climax?mid=<songmid> (or &name=&artist=&durationMs=).
func (s *server) handleClimax(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	mid := strings.TrimSpace(q.Get("mid"))
	if mid == "" {
		mid = strings.TrimSpace(q.Get("id"))
	}
	name := strings.TrimSpace(q.Get("name"))
	artist := strings.TrimSpace(q.Get("artist"))
	var durationMs int64
	if raw := strings.TrimSpace(q.Get("durationMs")); raw != "" {
		durationMs, _ = strconv.ParseInt(raw, 10, 64)
	}
	if durationMs <= 0 {
		if raw := strings.TrimSpace(q.Get("duration")); raw != "" {
			if sec, err := strconv.ParseInt(raw, 10, 64); err == nil && sec > 0 {
				durationMs = sec * 1000
			}
		}
	}

	var detail *Song
	cookieStr := s.cookieText(ctx)
	if mid != "" {
		if song, err := s.fetchSongDetail(ctx, cookieStr, mid); err == nil {
			detail = &song
			if name == "" {
				name = song.Name
			}
			if artist == "" {
				artist = song.Artist
			}
			if durationMs <= 0 && song.Duration > 0 {
				durationMs = int64(song.Duration) * 1000
			}
		} else if name == "" || artist == "" {
			httpx.Fail(w, 500, err.Error())
			return
		}
	}
	if name == "" || artist == "" {
		httpx.Fail(w, 400, "缺少 mid 或 name/artist 参数")
		return
	}

	if point, ok := climax.LookupKugouByMeta(ctx, name, artist, durationMs); ok {
		httpx.OK0(w, point)
		return
	}

	if detail != nil {
		if ly, err := s.getLyrics(ctx, cookieStr, *detail); err == nil && ly.Original != "" {
			if point, ok := climax.FromLRC(ly.Original, durationMs); ok {
				httpx.OK0(w, point)
				return
			}
		}
	}
	httpx.OK0(w, nil)
}
