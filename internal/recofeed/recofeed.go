// Package recofeed holds the tiny shared plumbing for the "刷歌推荐流"
// endpoints (wy / qq / kg / bd; qishui already serves /qs/api/feed).
//
// Every source module answers the same envelope so the App can use one parser:
//
//	{"code":200,"data":{"tracks":[...],"next_session":N,"has_more":true,"source":"wy"}}
//
// The App sends back `session` = the next_session it received last time and
// `played` = the ids it has already queued, so the server never repeats a song
// the user already heard in the current run.
package recofeed

import (
	"net/http"
	"strconv"
	"strings"
)

// Track is the common track shape consumed by MusicParsing.songFields on the App
// side (id / name / artist / album / durationMs / cover).
type Track struct {
	ID         string         `json:"id"`
	Name       string         `json:"name"`
	Artist     string         `json:"artist"`
	Album      string         `json:"album"`
	DurationMS int64          `json:"durationMs"`
	Cover      string         `json:"cover,omitempty"`
	Extra      map[string]any `json:"extra,omitempty"`
}

// ParsePlayed turns the comma separated `played` query param into a set.
func ParsePlayed(raw string) map[string]struct{} {
	out := make(map[string]struct{})
	for _, part := range strings.Split(raw, ",") {
		if v := strings.TrimSpace(part); v != "" {
			out[v] = struct{}{}
		}
	}
	return out
}

// ParseSession reads the `session` cursor (positive integer, default 1).
func ParseSession(r *http.Request) int {
	v, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("session")))
	if err != nil || v <= 0 {
		return 1
	}
	return v
}

// ParseLimit reads `n` clamped into [1, max], defaulting to def.
func ParseLimit(r *http.Request, def, max int) int {
	v, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("n")))
	if err != nil || v <= 0 {
		return def
	}
	if v > max {
		return max
	}
	return v
}

// Response builds the shared envelope payload. nextSession must be strictly
// greater than the session the client sent, so a stuck cursor still advances.
func Response(source string, tracks any, session, nextSession int) map[string]any {
	if nextSession <= session {
		nextSession = session + 1
	}
	return map[string]any{
		"tracks":       tracks,
		"next_session": nextSession,
		"has_more":     true,
		"source":       source,
	}
}
