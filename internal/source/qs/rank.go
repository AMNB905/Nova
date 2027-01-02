package qs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"ammusic/internal/httpx"
	"ammusic/internal/rankdto"
)

// 汽水音乐官方榜单（与 App 内置的 4 个官方榜一致）。
// 榜单详情走 PC 端匿名接口 /luna/pc/charts/{id}/，返回 chart.track_ranks（含名次涨跌）。
type qsChartDef struct {
	ID              string
	Name            string
	Description     string
	UpdateFrequency string
	TrackCount      int
}

var qsChartDefs = []qsChartDef{
	{
		ID:              "7036274230471712007",
		Name:            "热歌榜",
		Description:     "汽水音乐内每日热度最高的50首歌，每日更新",
		UpdateFrequency: "每日更新",
		TrackCount:      50,
	},
	{
		ID:              "7060812597884869927",
		Name:            "新歌榜",
		Description:     "汽水音乐新歌榜，每日更新",
		UpdateFrequency: "每日更新",
		TrackCount:      50,
	},
	{
		ID:              "7061475546400005410",
		Name:            "欧美热歌榜",
		Description:     "汽水音乐欧美热歌榜，每周更新",
		UpdateFrequency: "每周更新",
		TrackCount:      50,
	},
	{
		ID:              "7415959718721494311",
		Name:            "音乐人歌曲榜",
		Description:     "抖音音乐人开放平台上传歌曲，综合每周站内热度进行排序展示",
		UpdateFrequency: "每周更新",
		TrackCount:      50,
	},
}

type qsRankSong struct {
	trackItem
	Rank      int  `json:"rank"`
	RankDelta int  `json:"rankDelta,omitempty"`
	RankNew   bool `json:"rankNew,omitempty"`
}

func qsChartDefByID(id string) (qsChartDef, bool) {
	for _, def := range qsChartDefs {
		if def.ID == id {
			return def, true
		}
	}
	return qsChartDef{}, false
}

func (c *client) chartDetail(ctx context.Context, id string) (map[string]any, error) {
	if id == "" {
		return nil, errors.New("缺少榜单 id")
	}
	for _, ch := range id {
		if ch < '0' || ch > '9' {
			return nil, errors.New("榜单 id 格式不正确")
		}
	}
	url := c.apiBase + "/luna/pc/charts/" + id + "/?" + buildQuery(c.pcParams())
	root, err := c.anonJSON(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	chart := asMap(root["chart"])
	if chart == nil {
		return nil, fmt.Errorf("汽水榜单 %s 暂无数据", id)
	}
	return chart, nil
}

func qsChartPeriodLabel(period string) string {
	switch strings.ToLower(strings.TrimSpace(period)) {
	case "daily":
		return "每日更新"
	case "weekly":
		return "每周更新"
	case "monthly":
		return "每月更新"
	}
	return ""
}

func (c *client) handleRankList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.Fail(w, http.StatusMethodNotAllowed, "GET only")
		return
	}
	ctx := r.Context()
	boards := make([]rankdto.Board, len(qsChartDefs))
	var wg sync.WaitGroup
	for i, def := range qsChartDefs {
		wg.Add(1)
		go func(i int, def qsChartDef) {
			defer wg.Done()
			board := rankdto.Board{
				ID:              def.ID,
				Name:            def.Name,
				Group:           0,
				GroupName:       "官方榜",
				Description:     def.Description,
				UpdateFrequency: def.UpdateFrequency,
				TrackCount:      def.TrackCount,
				Note:            fmt.Sprintf("%s · %d 首", def.UpdateFrequency, def.TrackCount),
			}
			chart, err := c.chartDetail(ctx, def.ID)
			if err == nil {
				if title := strings.TrimSpace(jsonValueString(chart["title"])); title != "" {
					board.Name = title
				}
				style := asMap(chart["style"])
				if desc := strings.TrimSpace(jsonValueString(style["desc"])); desc != "" {
					board.Description = desc
				}
				if periodLabel := qsChartPeriodLabel(jsonValueString(chart["period"])); periodLabel != "" {
					board.UpdateFrequency = periodLabel
				}
				if count := int(asInt(chart["count_tracks"])); count > 0 {
					board.TrackCount = count
				}
				board.UpdatedAt = qsPublishDate(asInt(chart["release_time"]))
				board.Note = fmt.Sprintf("%s · %d 首", board.UpdateFrequency, board.TrackCount)
				cover := ""
				if u, ok := buildImageURL(style["title_url"], 640); ok {
					cover = upgradeQSImage(u)
				}
				if cover == "" {
					if u, ok := buildImageURL(style["bg_url"], 640); ok {
						cover = upgradeQSImage(u)
					}
				}
				board.Cover = cover
			}
			boards[i] = board
		}(i, def)
	}
	wg.Wait()
	httpx.OK200(w, map[string]any{"items": boards})
}

func (c *client) handleRankSongs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.Fail(w, http.StatusMethodNotAllowed, "GET only")
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	def, ok := qsChartDefByID(id)
	if !ok {
		httpx.Fail(w, http.StatusBadRequest, "未知汽水榜单")
		return
	}
	limit := phpInt(strings.TrimSpace(r.URL.Query().Get("limit")))
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}
	chart, err := c.chartDetail(r.Context(), id)
	if err != nil {
		httpx.Fail(w, http.StatusBadGateway, "汽水榜单获取失败: "+err.Error())
		return
	}
	name := strings.TrimSpace(jsonValueString(chart["title"]))
	if name == "" {
		name = def.Name
	}
	items := make([]qsRankSong, 0, limit)
	for _, raw := range asSlice(chart["track_ranks"]) {
		if len(items) >= limit {
			break
		}
		entry := asMap(raw)
		if entry == nil {
			continue
		}
		trackObj := asMap(entry["track"])
		if trackObj == nil {
			continue
		}
		item := c.toTrack(trackObj)
		rankObj := asMap(entry["rank"])
		if item.ID == "" {
			item.ID = jsonValueString(rankObj["track_id"])
		}
		if item.ID == "" {
			continue
		}
		rank := len(items) + 1
		delta := 0
		isNew := false
		if rankObj != nil {
			rawDelta := int(asInt(rankObj["rank_delta"]))
			if rawDelta < 0 {
				rawDelta = -rawDelta
			}
			switch strings.ToLower(strings.TrimSpace(jsonValueString(rankObj["rank_type"]))) {
			case "up", "rise", "rising":
				delta = rawDelta
			case "down", "drop", "fall", "falling":
				delta = -rawDelta
			case "new", "new_entry", "newentry":
				isNew = true
			}
		}
		items = append(items, qsRankSong{
			trackItem: item,
			Rank:      rank,
			RankDelta: delta,
			RankNew:   isNew,
		})
	}
	if len(items) == 0 {
		httpx.Fail(w, http.StatusBadGateway, "汽水榜单暂无歌曲")
		return
	}
	httpx.OK200(w, map[string]any{
		"id":          id,
		"name":        name,
		"period":      jsonValueString(chart["period"]),
		"updatedAt":   qsPublishDate(asInt(chart["release_time"])),
		"total":       len(items),
		"description": strings.TrimSpace(jsonValueString(asMap(chart["style"])["desc"])),
		"items":       items,
	})
}
