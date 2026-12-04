package xk

import (
	"context"
	"time"

	"ammusic/internal/deps"
)

// RefreshStatus is the exported form of xk_refresh_status(), used by the
// System admin panel so the refresh key never leaves the server.
func RefreshStatus(d *deps.Deps) map[string]any {
	h := &handlers{d: d}
	out := map[string]any{
		"generated":  h.manifestGenerated(),
		"ageSeconds": h.snapshotAge(),
		"categories": h.manifestCount("categories"),
		"authors":    h.manifestCount("authors"),
	}
	st := h.readState()
	if st == nil {
		out["running"] = false
		return out
	}
	out["running"] = !st.Done
	out["total"] = st.Total
	out["processed"] = st.Processed
	out["failed"] = len(st.Failed)
	out["done"] = st.Done
	out["startedAt"] = nilIfEmpty(st.StartedAt)
	out["finishedAt"] = nilIfEmpty(st.FinishedAt)
	return out
}

// RefreshStep processes the next chunk (at most xkChunk tasks). reset clears
// the persisted progress first, like ?reset=1 on the HTTP endpoint.
func RefreshStep(ctx context.Context, d *deps.Deps, reset bool) (map[string]any, error) {
	h := &handlers{d: d}
	if reset {
		h.clearState()
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	st, err := h.runRefreshStep(cctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"running":   !st.Done,
		"total":     st.Total,
		"processed": st.Processed,
		"failed":    len(st.Failed),
		"done":      st.Done,
	}, nil
}
