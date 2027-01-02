package bd

import (
	"fmt"
	"net/http"
	"strings"

	"ammusic/internal/httpx"
	"ammusic/internal/rankdto"
)

// 波点音乐原生榜单：
//   GET /bd/api/rank/list  （service/home/bangNew）
//   GET /bd/api/rank/songs?id=&limit=  （service/bang/{id}/musics，pn 从 1 开始）
//
// bangNew 的根 data 是数组，不能走 winAPI（只取对象），这里用 winRawRequest 取根 JSON。
// H5 外链榜（bangType=qq、没有 id）直接跳过。

type bdRankSong struct {
	Song
	Rank int `json:"rank"`
}

func (s *service) handleRankList(w http.ResponseWriter, r *http.Request, creds *Credentials) {
	if !bdRequireMethod(w, r, http.MethodGet) {
		return
	}
	_, root, err := s.winRawRequest(r.Context(), http.MethodGet, "service/home/bangNew", nil, nil, creds, "", nil)
	if err != nil {
		bdFail(w, err)
		return
	}
	modules := jArray(root, "data")
	boards := make([]rankdto.Board, 0, 24)
	seen := map[string]bool{}
	group := 0
	for _, mod := range modules {
		moduleID := jText(mod, "moduleId")
		moduleName := strings.TrimSpace(jText(mod, "moduleName"))
		if moduleName == "" {
			moduleName = "榜单"
		}
		bangs := jArray(mod, "bangList")
		if len(bangs) == 0 {
			continue
		}
		groupHasBoard := false
		for _, bang := range bangs {
			if !strings.EqualFold(strings.TrimSpace(jText(bang, "bangType")), "bodian") {
				continue
			}
			id := strings.TrimSpace(jText(bang, "id"))
			name := strings.TrimSpace(jText(bang, "name"))
			if id == "" || id == "0" || name == "" || seen[id] {
				continue
			}
			seen[id] = true
			groupHasBoard = true
			total := bdRankInt(bang, "total")
			totalStr := strings.TrimSpace(jText(bang, "totalStr"))
			if totalStr == "" && total > 0 {
				totalStr = fmt.Sprintf("%d 首", total)
			}
			pubStr := strings.TrimSpace(jText(bang, "pubStr"))
			noteParts := make([]string, 0, 2)
			if pubStr != "" {
				noteParts = append(noteParts, pubStr)
			}
			if totalStr != "" {
				noteParts = append(noteParts, totalStr)
			}
			boards = append(boards, rankdto.Board{
				ID:              id,
				Name:            name,
				Group:           group,
				GroupName:       moduleName,
				Note:            strings.Join(noteParts, " · "),
				Cover:           bdArtworkURL(jText(bang, "pic")),
				UpdateFrequency: pubStr,
				TrackCount:      total,
				UpdatedAt:       strings.TrimSpace(jText(bang, "pub")),
			})
		}
		if groupHasBoard {
			_ = moduleID
			group++
		}
	}
	if len(boards) == 0 {
		httpx.Fail(w, http.StatusBadGateway, "波点榜单目录为空")
		return
	}
	httpx.OK200(w, map[string]any{"items": boards})
}

func (s *service) handleRankSongs(w http.ResponseWriter, r *http.Request, creds *Credentials) {
	if !bdRequireMethod(w, r, http.MethodGet) {
		return
	}
	q := r.URL.Query()
	id := strings.TrimSpace(q.Get("id"))
	if !positiveDigits(id) {
		httpx.Fail(w, http.StatusBadRequest, "id 参数不正确")
		return
	}
	limit := bdRankIntValue(q.Get("limit"), 50)
	if limit < 1 {
		limit = 1
	}
	if limit > 100 {
		limit = 100
	}
	ctx := r.Context()
	data, err := s.winAPI(ctx, http.MethodGet, "service/bang/"+id+"/musics",
		[][2]string{{"pn", "1"}, {"rn", fmt.Sprintf("%d", limit)}}, nil, creds, "", nil)
	if err != nil {
		bdFail(w, err)
		return
	}
	musics := jArray(data, "musics")
	items := make([]bdRankSong, 0, len(musics))
	for _, raw := range musics {
		if len(items) >= limit {
			break
		}
		song := parseSongWire(raw)
		if song == nil {
			continue
		}
		items = append(items, bdRankSong{Song: *song, Rank: len(items) + 1})
	}
	if len(items) == 0 {
		httpx.Fail(w, http.StatusBadGateway, "波点榜单暂无歌曲")
		return
	}
	total := bdRankInt(data, "total")
	if total < len(items) {
		total = len(items)
	}
	httpx.OK200(w, map[string]any{
		"id":        id,
		"name":      strings.TrimSpace(jText(data, "name")),
		"total":     total,
		"updatedAt": strings.TrimSpace(jText(data, "pub")),
		"items":     items,
	})
}

func bdRankInt(m obj, key string) int {
	if m == nil {
		return 0
	}
	return jInt(m, key)
}

func bdRankIntValue(raw string, def int) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def
	}
	n := 0
	for _, ch := range raw {
		if ch < '0' || ch > '9' {
			return def
		}
		n = n*10 + int(ch-'0')
		if n > 1_000_000 {
			return def
		}
	}
	return n
}
