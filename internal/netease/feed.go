package netease

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// 私人 FM（无限流）——「刷歌推荐流」的网易云实现。
//
// 逆向依据（2026-12 实测，详见 C:\逆向\网易云私人FM无限流逆向报告.md）：
//   - GET /api/v1/radio/get 带 MUSIC_U 返回扁平结构：
//     {"code":200,"popAdjust":false,"data":[歌曲...],"tag":"",...}
//   - 每批固定 3 首左右，连续调用给出不同歌曲，天然适合「一直刷」；
//   - 单首字段风格与 /api/v1/discovery/simiSong 一致（artists/album/duration 毫秒），
//     直接复用 Song 模型。

const (
	// PathRadioGet 私人 FM 取流接口。
	PathRadioGet = "/api/v1/radio/get"

	// radioDelay 两次取流之间的间隔，避免连打触发风控（实测上游限流时返回 code=-460）。
	radioDelay = 150 * time.Millisecond

	feedRadioMaxCalls = 6
	feedDefaultLimit  = 6
	feedMaxLimit      = 15
)

// RadioResult /api/v1/radio/get 返回（上游真实外形是扁平的）。
//
// 实测外形：
//
//	{"code":200,"popAdjust":false,"data":[歌曲...],"tag":"","extTransMap":{...}}
//
// data 直接是歌曲数组；UnmarshalJSON 另外兼容 data 为对象的少见外形。
type RadioResult struct {
	Code        int             `json:"code"`
	PopAdjust   bool            `json:"popAdjust"`
	Tag         string          `json:"tag"`
	ExtTransMap json.RawMessage `json:"extTransMap"`
	Songs       []Song          `json:"data"`
}

// UnmarshalJSON 兼容 data 是数组（实测主外形）或对象两种写法。
func (r *RadioResult) UnmarshalJSON(b []byte) error {
	var env struct {
		Code        int             `json:"code"`
		PopAdjust   bool            `json:"popAdjust"`
		Tag         string          `json:"tag"`
		ExtTransMap json.RawMessage `json:"extTransMap"`
		Data        json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(b, &env); err != nil {
		return err
	}
	r.Code, r.PopAdjust, r.Tag, r.ExtTransMap = env.Code, env.PopAdjust, env.Tag, env.ExtTransMap
	raw := bytes.TrimSpace(env.Data)
	if len(raw) == 0 || string(raw) == "null" {
		r.Songs = nil
		return nil
	}
	if raw[0] == '[' {
		var songs []Song
		if err := json.Unmarshal(raw, &songs); err != nil {
			return fmt.Errorf("decode radio song array: %w", err)
		}
		r.Songs = songs
		return nil
	}
	var obj struct {
		PopAdjust   bool            `json:"popAdjust"`
		Tag         string          `json:"tag"`
		ExtTransMap json.RawMessage `json:"extTransMap"`
		Data        []Song          `json:"data"`
		Songs       []Song          `json:"songs"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return fmt.Errorf("decode radio data object: %w", err)
	}
	r.Songs = obj.Data
	if len(r.Songs) == 0 {
		r.Songs = obj.Songs
	}
	if obj.PopAdjust {
		r.PopAdjust = true
	}
	if obj.Tag != "" {
		r.Tag = obj.Tag
	}
	if len(obj.ExtTransMap) > 0 {
		r.ExtTransMap = obj.ExtTransMap
	}
	return nil
}

// RadioSongs 拉取一批私人FM 歌曲（实测约 3 首）。
func (c *Client) RadioSongs(ctx context.Context) (*RadioResult, error) {
	var out RadioResult
	if err := c.GetJSON(ctx, PathRadioGet, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FeedItem 是刷歌推荐流对外输出的一条曲目（字段与 App 解析口径对齐）。
type FeedItem struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Artist     string `json:"artist"`
	Album      string `json:"album"`
	DurationMS int64  `json:"durationMs"`
	Cover      string `json:"cover,omitempty"`
}

// RadioFeed 循环拉私人FM 直到凑满 limit 首或达到调用上限。
//
// exclude 是调用方已经喂过的歌曲 id（App 侧 played 参数），不会被再次返回；
// 同一批内按歌曲 id 去重，过滤 id<=0 与空歌名的脏数据。
// 上游中途失败但已拿到部分结果时保留已有结果；首批就失败才返回错误。
func (c *Client) RadioFeed(ctx context.Context, limit int, exclude map[int64]struct{}) ([]FeedItem, error) {
	if limit <= 0 {
		limit = feedDefaultLimit
	}
	if limit > feedMaxLimit {
		limit = feedMaxLimit
	}
	seen := make(map[int64]struct{}, limit*2)
	for id := range exclude {
		seen[id] = struct{}{}
	}
	items := make([]FeedItem, 0, limit)
	var lastErr error
loop:
	for calls := 0; calls < feedRadioMaxCalls; calls++ {
		if len(items) >= limit {
			break
		}
		if calls > 0 {
			select {
			case <-ctx.Done():
				lastErr = ctx.Err()
				break loop
			case <-time.After(radioDelay):
			}
		}
		rad, err := c.RadioSongs(ctx)
		if err != nil {
			lastErr = err
			break
		}
		for _, s := range rad.Songs {
			if len(items) >= limit {
				break
			}
			if s.ID <= 0 || strings.TrimSpace(s.Name) == "" {
				continue
			}
			if _, dup := seen[s.ID]; dup {
				continue
			}
			seen[s.ID] = struct{}{}
			items = append(items, radioFeedItem(s))
		}
	}
	if len(items) == 0 {
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, fmt.Errorf("radio feed returned no usable songs")
	}
	return items, nil
}

func radioFeedItem(s Song) FeedItem {
	it := FeedItem{
		ID:         strconv.FormatInt(s.ID, 10),
		Name:       strings.TrimSpace(s.Name),
		Artist:     strings.ReplaceAll(s.SingerNames(), "/", "、"),
		DurationMS: s.DurationMS(),
	}
	if al := s.AlbumOf(); al != nil {
		it.Album = al.Name
		it.Cover = al.PicURL
	}
	return it
}
