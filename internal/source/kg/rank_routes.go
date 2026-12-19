package kg

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"ammusic/internal/httpx"
)

func rankFail(w http.ResponseWriter, err error) {
	if errors.Is(err, context.DeadlineExceeded) {
		httpx.Fail(w, 504, "酷狗排行榜超时")
		return
	}
	kgFail(w, 502, err)
}

// rankQueryInt 读取整数查询参数；缺省返回 def，非法值返回 ok=false。
func rankQueryInt(r *http.Request, key string, def int) (int, bool) {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return def, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, false
	}
	return n, true
}

// handleRankRoute dispatches the Kugou ranking endpoints. It reports whether p
// matched one of them.
func (s *service) handleRankRoute(w http.ResponseWriter, r *http.Request, p, cookie string) bool {
	q := r.URL.Query()
	switch p {
	case "/api/rank/list":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return true
		}
		page, ok := rankQueryInt(r, "page", 1)
		if !ok {
			httpx.Fail(w, 400, "page 参数必须是整数")
			return true
		}
		pageSize, ok := rankQueryInt(r, "pagesize", 200)
		if !ok {
			httpx.Fail(w, 400, "pagesize 参数必须是整数")
			return true
		}
		page = clampInt(page, 1, 1000)
		pageSize = clampInt(pageSize, 1, 500)
		parentID := strings.TrimSpace(firstNonEmpty(q.Get("parent_id"), "0"))
		ctx, cancel := context.WithTimeout(r.Context(), rankCallTimeout)
		defer cancel()
		data, err := s.rankList(ctx, cookie, page, pageSize, parentID)
		if err != nil {
			rankFail(w, err)
			return true
		}
		items := data.Info
		classify := strings.TrimSpace(q.Get("classify"))
		if classify != "" {
			filtered := make([]json.RawMessage, 0, len(items))
			for _, raw := range items {
				var head struct {
					Classify flexInt `json:"classify"`
				}
				if json.Unmarshal(raw, &head) == nil && strconv.Itoa(int(head.Classify)) == classify {
					filtered = append(filtered, raw)
				}
			}
			items = filtered
		}
		httpx.OK200(w, map[string]any{
			"page":          page,
			"pagesize":      pageSize,
			"total":         int(data.Total),
			"count":         len(items),
			"classifyNames": rankClassifyNames,
			"items":         items,
		})
		return true

	case "/api/rank/info":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return true
		}
		rankID := strings.TrimSpace(q.Get("rankid"))
		if rankID == "" {
			httpx.Fail(w, 400, "缺少 rankid 参数")
			return true
		}
		ctx, cancel := context.WithTimeout(r.Context(), rankCallTimeout)
		defer cancel()
		data, err := s.rankInfo(ctx, cookie, rankID)
		if err != nil {
			rankFail(w, err)
			return true
		}
		httpx.OK200(w, data)
		return true

	case "/api/rank/song":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return true
		}
		rankID := strings.TrimSpace(q.Get("rankid"))
		if rankID == "" {
			httpx.Fail(w, 400, "缺少 rankid 参数")
			return true
		}
		page, ok := rankQueryInt(r, "page", 1)
		if !ok {
			httpx.Fail(w, 400, "page 参数必须是整数")
			return true
		}
		pageSize, ok := rankQueryInt(r, "pagesize", 30)
		if !ok {
			httpx.Fail(w, 400, "pagesize 参数必须是整数")
			return true
		}
		page = clampInt(page, 1, 1000)
		pageSize = clampInt(pageSize, 1, 100)
		rankCID := strings.TrimSpace(q.Get("rank_cid"))
		ctx, cancel := context.WithTimeout(r.Context(), rankCallTimeout)
		defer cancel()
		res, err := s.rankSongs(ctx, cookie, rankID, page, pageSize, rankCID)
		if err != nil {
			rankFail(w, err)
			return true
		}
		httpx.OK200(w, map[string]any{
			"rankid":   rankID,
			"rank_cid": rankCID,
			"page":     page,
			"pagesize": pageSize,
			"total":    int(res.Total),
			"count":    len(res.Info),
			"items":    res.Info,
		})
		return true

	case "/api/rank/songs":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return true
		}
		rankID := strings.TrimSpace(q.Get("rankid"))
		if rankID == "" {
			httpx.Fail(w, 400, "缺少 rankid 参数")
			return true
		}
		limit, ok := rankQueryInt(r, "limit", 0)
		if !ok {
			httpx.Fail(w, 400, "limit 参数必须是整数")
			return true
		}
		if limit < 0 {
			limit = 0
		}
		if limit > rankSongMaxSize {
			limit = rankSongMaxSize
		}
		rankCID := strings.TrimSpace(q.Get("rank_cid"))
		ctx, cancel := context.WithTimeout(r.Context(), rankCallTimeout+15*time.Second)
		defer cancel()
		items, total, err := s.rankSongsAll(ctx, cookie, rankID, rankCID, limit)
		if err != nil {
			rankFail(w, err)
			return true
		}
		httpx.OK200(w, map[string]any{
			"rankid":   rankID,
			"rank_cid": rankCID,
			"total":    total,
			"count":    len(items),
			"items":    items,
		})
		return true

	case "/api/rank/vols":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return true
		}
		rankID := strings.TrimSpace(q.Get("rankid"))
		if rankID == "" {
			httpx.Fail(w, 400, "缺少 rankid 参数")
			return true
		}
		ctx, cancel := context.WithTimeout(r.Context(), rankCallTimeout)
		defer cancel()
		data, err := s.rankVols(ctx, cookie, rankID)
		if err != nil {
			rankFail(w, err)
			return true
		}
		httpx.OK200(w, data)
		return true
	}
	return false
}
