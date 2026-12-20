package kg

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"ammusic/internal/httpx"
)

func recommendFail(w http.ResponseWriter, err error) {
	if errors.Is(err, context.DeadlineExceeded) {
		httpx.Fail(w, 504, "酷狗推荐歌单超时")
		return
	}
	kgFail(w, 502, err)
}

// handleRecommendRoute dispatches the Kugou recommended playlist endpoint.
// It reports whether p matched.
func (s *service) handleRecommendRoute(w http.ResponseWriter, r *http.Request, p, cookie string) bool {
	if p != "/api/recommend/playlists" {
		return false
	}
	if r.Method != http.MethodGet {
		httpx.Fail(w, 405, "GET only")
		return true
	}
	q := r.URL.Query()
	page, ok := rankQueryInt(r, "page", 1)
	if !ok {
		httpx.Fail(w, 400, "page 参数必须是整数")
		return true
	}
	pageSize, ok := rankQueryInt(r, "pagesize", 16)
	if !ok {
		httpx.Fail(w, 400, "pagesize 参数必须是整数")
		return true
	}
	moduleID, ok := rankQueryInt(r, "module_id", 15)
	if !ok {
		httpx.Fail(w, 400, "module_id 参数必须是整数")
		return true
	}
	withTag, ok := rankQueryInt(r, "withtag", 0)
	if !ok {
		httpx.Fail(w, 400, "withtag 参数必须是整数")
		return true
	}
	sort, ok := rankQueryInt(r, "sort", 0)
	if !ok {
		httpx.Fail(w, 400, "sort 参数必须是整数")
		return true
	}
	categoryID, ok := rankQueryInt(r, "categoryid", 0)
	if !ok {
		httpx.Fail(w, 400, "categoryid 参数必须是整数")
		return true
	}
	ugc, ok := rankQueryInt(r, "ugc", 0)
	if !ok {
		httpx.Fail(w, 400, "ugc 参数必须是整数")
		return true
	}
	isSelected, ok := rankQueryInt(r, "is_selected", 0)
	if !ok {
		httpx.Fail(w, 400, "is_selected 参数必须是整数")
		return true
	}
	opt := recommendOptions{
		Page:       clampInt(page, 1, 1000),
		PageSize:   clampInt(pageSize, 1, 50),
		ModuleID:   clampInt(moduleID, 1, 1000),
		AreaCode:   strings.TrimSpace(q.Get("area_code")),
		WithTag:    clampInt(withTag, 0, 1),
		WithSong:   0, // 推荐列表只需歌单元信息，不拉每单内嵌曲目，避免 700KB 级响应
		Sort:       sort,
		CategoryID: categoryID,
		UGC:        ugc,
		IsSelected: isSelected,
	}
	ctx, cancel := context.WithTimeout(r.Context(), recommendCallTimeout)
	defer cancel()
	res, err := s.recommendPlaylists(ctx, cookie, opt)
	if err != nil {
		recommendFail(w, err)
		return true
	}
	items := recommendPlaylistItems(res.SpecialList)
	httpx.OK200(w, map[string]any{
		"page":      opt.Page,
		"pagesize":  opt.PageSize,
		"module_id": opt.ModuleID,
		"has_next":  int(res.HASNext) != 0,
		"session":   res.Session,
		"count":     len(items),
		"items":     items,
	})
	return true
}
