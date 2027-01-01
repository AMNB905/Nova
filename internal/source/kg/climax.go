package kg

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"ammusic/internal/climax"
	"ammusic/internal/httpx"
)

// lookupKugouClimax reads the public mobile song-info endpoint, which carries
// climax_info.start_time / end_time (milliseconds) for most Kugou tracks.
// No login, signature, or app credentials are required.
func (s *service) lookupKugouClimax(ctx context.Context, hash string) (climax.Point, bool) {
	hash = strings.TrimSpace(hash)
	if len(hash) != 32 {
		return climax.Point{}, false
	}
	u := "https://m.kugou.com/app/i/getSongInfo.php?cmd=playInfo&hash=" + url.QueryEscape(hash)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return climax.Point{}, false
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0 Mobile Safari/537.36")
	req.Header.Set("Referer", "https://www.kugou.com/")
	resp, err := s.client.Do(req)
	if err != nil {
		return climax.Point{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return climax.Point{}, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return climax.Point{}, false
	}
	root, ok := decodeJSONObject(body)
	if !ok {
		return climax.Point{}, false
	}
	info, ok := root["climax_info"].(map[string]any)
	if !ok {
		return climax.Point{}, false
	}
	start, ok1 := jLong(info, "start_time")
	end, ok2 := jLong(info, "end_time")
	if !ok1 || !ok2 || start <= 0 || end <= start {
		return climax.Point{}, false
	}
	return climax.Point{StartMs: start, EndMs: end}, true
}

func (s *service) handleClimax(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.Fail(w, 405, "GET only")
		return
	}
	q := r.URL.Query()
	hash := strings.TrimSpace(firstNonEmpty(q.Get("hash"), q.Get("id")))
	if point, ok := s.lookupKugouClimax(r.Context(), hash); ok {
		httpx.OK200(w, point)
		return
	}
	// Optional exact-match lookup when only title/artist metadata is known.
	name := strings.TrimSpace(q.Get("name"))
	artist := strings.TrimSpace(q.Get("artist"))
	durationMs := int64(0)
	if raw := strings.TrimSpace(q.Get("durationMs")); raw != "" {
		durationMs, _ = strconv.ParseInt(raw, 10, 64)
	}
	if name != "" && artist != "" && durationMs > 0 {
		if point, ok := climax.LookupKugouByMeta(r.Context(), name, artist, durationMs); ok {
			httpx.OK200(w, point)
			return
		}
	}
	// Fallback: repeated-block analysis of the song's own timed lyric.
	if len(hash) == 32 {
		song := &Song{
			ID:         firstNonEmpty(q.Get("album_audio_id"), hash),
			RemoteID:   hash,
			DurationMs: durationMs,
			PlatformData: map[string]string{
				"hash":           hash,
				"album_audio_id": strings.TrimSpace(q.Get("album_audio_id")),
			},
		}
		if ly := s.fetchKugouLyrics(r.Context(), song); ly != nil && ly.OriginalLrc != "" {
			if point, ok := climax.FromLRC(ly.OriginalLrc, durationMs); ok {
				httpx.OK200(w, point)
				return
			}
		}
	}
	httpx.OK200(w, nil)
}
