package bd

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"ammusic/internal/httpx"
	"ammusic/internal/recofeed"
	"ammusic/internal/upstream"
)

// ---------------------------------------------------------------------------
// /bd/api/feed —— 波点音乐刷歌推荐流
// ---------------------------------------------------------------------------
//
// 逆向依据（2026-12 实测，详见 C:\逆向\波点汽水刷歌流调研报告.md）：
//   - GET https://bd-api.kuwo.cn/api/service/music/recommendList?size=N
//     必须带 6 个匿名头：devId / plat=android / ver=5.9.7 / channel=bodian /
//     qimei36 / svrVer=1.0；缺 devId 回 402，缺 qimei36 回 400；
//   - data.musicList[] 每首 30 条左右，多次调用有重叠，需要按 id 去重；
//   - 曲目字段与每日推荐一致，直接复用 parseSongWire 落成标准 Song，App 用
//     现有的波点解析器消费；播放走已有的 /bd/api/stream?musicId=。

const (
	bdFeedRecommendPath = "https://bd-api.kuwo.cn/api/service/music/recommendList"
	bdFeedMaxRounds     = 3
	bdFeedMaxLimit      = 12
	bdFeedTimeout       = 12 * time.Second
	bdFeedUA            = "Mozilla/5.0 (Linux; Android 15; 23013RK75C Build/AP3A) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/120.0.0.0 Mobile Safari/537.36"
)

func (s *service) handleFeed(w http.ResponseWriter, r *http.Request, creds *Credentials) {
	if !bdRequireMethod(w, r, http.MethodGet) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	limit := recofeed.ParseLimit(r, 6, bdFeedMaxLimit)
	session := recofeed.ParseSession(r)
	played := recofeed.ParsePlayed(httpx.Q(r, "played"))

	devID := strings.TrimSpace(bdFeedDevID(s, creds))
	seen := make(map[string]struct{}, len(played)+64)
	for id := range played {
		seen[id] = struct{}{}
	}
	songs := make([]Song, 0, limit)
	var lastErr error
	for round := 0; round < bdFeedMaxRounds && len(songs) < limit; round++ {
		size := limit * 2
		if size < 12 {
			size = 12
		}
		if size > 30 {
			size = 30
		}
		rows, err := s.fetchBDRecommendRows(ctx, devID, size)
		if err != nil {
			lastErr = err
			continue
		}
		if len(rows) == 0 {
			break
		}
		added := 0
		for _, row := range rows {
			if len(songs) >= limit {
				break
			}
			song := parseSongWire(row)
			if song == nil {
				continue
			}
			id := strings.TrimSpace(song.ID)
			if id == "" {
				continue
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			songs = append(songs, *song)
			added++
		}
		if added == 0 {
			break
		}
	}
	if len(songs) == 0 && lastErr != nil {
		httpx.Fail(w, http.StatusBadGateway, "波点推荐流失败："+lastErr.Error())
		return
	}
	httpx.OK200(w, recofeed.Response("bodian", songs, session, session+1))
}

func bdFeedDevID(s *service, creds *Credentials) string {
	if creds != nil {
		if v := strings.TrimSpace(creds.DevID); v != "" {
			return v
		}
	}
	if s != nil {
		if v := strings.TrimSpace(s.fallbackDeviceID); v != "" {
			return v
		}
	}
	return "e14f23e4c281f18a1fa032999fef9d6b"
}

// fetchBDRecommendRows 匿名调波点 recommendList（不走登录态，登录票据对推荐流无增益，
// 且 App 端未登录也能取）。
func (s *service) fetchBDRecommendRows(ctx context.Context, devID string, size int) ([]obj, error) {
	u := bdFeedRecommendPath + "?size=" + url.QueryEscape(fmt.Sprintf("%d", size))
	headers := map[string]string{
		"devId":      devID,
		"plat":       "android",
		"ver":        "5.9.7",
		"channel":    "bodian",
		"qimei36":    devID,
		"svrVer":     "1.0",
		"User-Agent": bdFeedUA,
		"Accept":     "application/json",
	}
	resp, err := s.up.Do(ctx, upstream.Request{
		Method:  http.MethodGet,
		URL:     u,
		Headers: headers,
		Timeout: bdFeedTimeout,
	})
	if err != nil {
		return nil, err
	}
	if resp.Status != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.Status)
	}
	var raw struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(resp.Body, &raw); err != nil {
		return nil, fmt.Errorf("响应格式无效")
	}
	// 波点成功码：200（旧口径 0 也兼容）。
	if raw.Code != 200 && raw.Code != 0 {
		msg := strings.TrimSpace(raw.Msg)
		if msg == "" {
			msg = "上游拒绝"
		}
		return nil, fmt.Errorf("%s（code=%d）", msg, raw.Code)
	}
	var data obj
	if len(raw.Data) > 0 {
		_ = json.Unmarshal(raw.Data, &data)
	}
	if data == nil {
		return nil, nil
	}
	return jArray(data, "musicList", "list", "songs"), nil
}
