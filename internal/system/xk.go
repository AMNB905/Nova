package system

import (
	"context"
	"net/http"

	"ammusic/internal/source/xk"
)

type xkStat struct {
	Generated  string
	AgeSeconds int64
	Categories int
	Authors    int
}

// xkStatus is the read-only snapshot summary used by the dashboard.
func (s *srv) xkStatus(ctx context.Context) xkStat {
	m := xk.RefreshStatus(s.d)
	return xkStat{
		Generated:  toStr(m["generated"]),
		AgeSeconds: toInt(m["ageSeconds"]),
		Categories: int(toInt(m["categories"])),
		Authors:    int(toInt(m["authors"])),
	}
}

func (s *srv) actionXKStatus(w http.ResponseWriter, ctx context.Context) {
	out := xk.RefreshStatus(s.d)
	out["code"] = 0
	writeJSON(w, http.StatusOK, out)
}

func (s *srv) actionXKStep(w http.ResponseWriter, r *http.Request) {
	out, err := xk.RefreshStep(r.Context(), s.d, r.URL.Query().Get("reset") == "1")
	if err != nil {
		writeCode(w, http.StatusInternalServerError, 500, err.Error())
		return
	}
	out["code"] = 0
	writeJSON(w, http.StatusOK, out)
}
