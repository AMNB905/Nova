package wy

import (
	"net/http"
	"strconv"
	"sync"

	"ammusic/internal/httpx"
	"ammusic/internal/netease"
)

// encyclopedia 聚合网易云歌曲百科：基础乐理 / 制作名单 / 发行信息 / 歌手卡片 /
// 相似歌曲 / 相关歌单。App 只打这一个接口，避免端上串行请求多个上游。
func (rt *router) encyclopedia(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	if !rt.guard(w, r, "wy") {
		return
	}
	id := httpx.Q(r, "id")
	if id == "" {
		httpx.Fail(w, http.StatusBadRequest, "缺少歌曲 id")
		return
	}
	credential := rt.serviceCookie(r)
	rt.serveCachedJSON(w, r, "encyclopedia", credential, func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		cl := rt.newRevClient(r)

		var (
			wg        sync.WaitGroup
			page      netease.Encyclopedia
			pageErr   error
			credits   []netease.EncyclopediaCreditsRole
			legacy    netease.LegacySongDetail
			legacyErr error
		)
		wg.Add(3)
		go func() {
			defer wg.Done()
			page, pageErr = cl.EncyclopediaPage(ctx, id)
		}()
		go func() {
			defer wg.Done()
			credits, _ = cl.EncyclopediaCredits(ctx, id)
		}()
		go func() {
			defer wg.Done()
			legacy, legacyErr = cl.LegacySongDetail(ctx, id)
		}()
		wg.Wait()

		if pageErr != nil && legacyErr != nil {
			httpx.Fail(w, http.StatusBadGateway, "歌曲百科获取失败")
			return
		}
		out := page
		out.ID = id
		if legacyErr == nil {
			netease.ApplyLegacyDetail(&out, legacy)
		}
		if len(credits) > 0 {
			out.Credits = credits
		}
		if len(legacy.Artists) > 0 {
			artistID := ""
			if ids := legacy.Artists; len(ids) > 0 {
				artistID = anyID(ids[0].ID)
			}
			if artistID != "" {
				if artist, err := cl.ArtistSummary(ctx, artistID); err == nil && artist != nil {
					out.Artist = artist
				}
			}
		}
		httpx.OK0(w, out)
	})
}

func anyID(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		if x > 0 {
			return strconv.FormatInt(int64(x), 10)
		}
	}
	return ""
}
