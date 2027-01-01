package bd

import (
	"net/http"
	"strconv"
	"strings"

	"ammusic/internal/climax"
	"ammusic/internal/httpx"
)

// handleClimax returns the chorus interval for a Bodian song.
// GET /bd/api/climax?musicId=<id> (optional &name=&artist=&durationMs=).
func (s *service) handleClimax(w http.ResponseWriter, r *http.Request, creds *Credentials) {
	if !bdRequireMethod(w, r, http.MethodGet) {
		return
	}
	q := r.URL.Query()
	musicID := strings.TrimSpace(firstNonEmpty(q.Get("musicId"), q.Get("id")))
	if musicID == "" {
		httpx.Fail(w, http.StatusBadRequest, "缺少 musicId")
		return
	}
	if !positiveDigits(musicID) {
		httpx.Fail(w, http.StatusBadRequest, "musicId 格式不正确")
		return
	}
	ctx := r.Context()
	song, err := s.getSongWin(ctx, creds, musicID)
	if err != nil {
		bdFail(w, err)
		return
	}
	if song != nil && song.ClimaxStartMs > 0 && song.ClimaxEndMs > song.ClimaxStartMs {
		httpx.OK200(w, climax.Point{StartMs: song.ClimaxStartMs, EndMs: song.ClimaxEndMs})
		return
	}
	name := strings.TrimSpace(firstNonEmpty(q.Get("name"), songTitle(song)))
	artist := strings.TrimSpace(firstNonEmpty(q.Get("artist"), songArtist(song)))
	durationMs := songDurationMs(song)
	if raw := strings.TrimSpace(q.Get("durationMs")); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil && v > 0 {
			durationMs = v
		}
	}
	if name != "" && artist != "" {
		if point, ok := climax.LookupKugouByMeta(ctx, name, artist, durationMs); ok {
			httpx.OK200(w, point)
			return
		}
	}
	// Fallback: repeated-block analysis of the song's own timed lyric.
	if song != nil {
		if id, err := strconv.ParseFloat(musicID, 64); err == nil {
			if ly, err := newParser(s, creds).lyrics(ctx, id, song.Title, song.Artist); err == nil && ly != nil {
				lrc := ly.LRC
				if lrc == "" {
					lrc = ly.OriginalLrc
				}
				if point, ok := climax.FromLRC(lrc, song.DurationMs); ok {
					httpx.OK200(w, point)
					return
				}
			}
		}
	}
	httpx.OK200(w, nil)
}

func songTitle(s *Song) string {
	if s == nil {
		return ""
	}
	return s.Title
}

func songArtist(s *Song) string {
	if s == nil {
		return ""
	}
	return s.Artist
}

func songDurationMs(s *Song) int64 {
	if s == nil {
		return 0
	}
	return s.DurationMs
}
