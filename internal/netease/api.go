package netease

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"sync"
)

// SimiSongs 拉取相似歌曲。
//
//	songID 必填；limit 默认 10（网易云上限 100）；offset 默认 0。
//
// 实测（2026-12）：不带 MUSIC_U 也能返回数据，带登录态结果更完整。
func (c *Client) SimiSongs(ctx context.Context, songID int64, limit, offset int) (*SimiSongResult, error) {
	if songID <= 0 {
		return nil, fmt.Errorf("songID is required")
	}
	if limit <= 0 {
		limit = 10
	}
	if limit > 100 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	path := Query(PathSimiSong, map[string]string{
		"songid": strconv.FormatInt(songID, 10),
		"limit":  strconv.Itoa(limit),
		"offset": strconv.Itoa(offset),
	})
	var out SimiSongResult
	if err := c.GetJSON(ctx, path, &out); err != nil {
		return nil, err
	}
	// 上游对 simiSong 的 limit 不生效（实测 limit=3 仍回 5 条），这里本地截断，
	// 否则调用方按 limit 分页会错位。
	if len(out.Songs) > limit {
		out.Songs = out.Songs[:limit]
	}
	return &out, nil
}

// SimiPlaylists 相似歌单。
func (c *Client) SimiPlaylists(ctx context.Context, songID int64, limit, offset int) (json.RawMessage, error) {
	path := Query(PathSimiPlaylist, map[string]string{
		"songid": strconv.FormatInt(songID, 10),
		"limit":  strconv.Itoa(orDefault(limit, 10)),
		"offset": strconv.Itoa(offset),
	})
	return c.rawJSON(ctx, path)
}

// SimiUsers 相似用户。
func (c *Client) SimiUsers(ctx context.Context, songID int64) (json.RawMessage, error) {
	path := Query(PathSimiUser, map[string]string{"songid": strconv.FormatInt(songID, 10)})
	return c.rawJSON(ctx, path)
}

// RecommendSongs 每日推荐歌曲（需登录态，返回 dailySongs）。
//
// /api/v3/discovery/recommend/songs 实测在无 cookie 下也能返回，
// 但内容与账号画像相关，建议带上 MUSIC_U。
func (c *Client) RecommendSongs(ctx context.Context) (*RecommendSongsResult, error) {
	var out RecommendSongsResult
	if err := c.GetJSON(ctx, PathRecommendSongs, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RecommendSongsHistory 最近推荐历史（需黑胶 VIP，否则 songs=null）。
func (c *Client) RecommendSongsHistory(ctx context.Context) (json.RawMessage, error) {
	return c.rawJSON(ctx, PathRecommendSongsHistory)
}

// PersonalizedFeed 个性化推荐瀑布流（明文可用版本）。
//
//	limit 卡片数，cursor 翻页游标（首次空）。
//
// /api/personalized/block/old/v2 的 data 是数组（OldBlock 外形），
// /api/personalized/block/feed/v2 的 data 是对象（Block 外形且需 weapi 加密体）。
// 默认走 old/v2，返回统一的 FeedView。
func (c *Client) PersonalizedFeed(ctx context.Context, limit int, cursor string) (*FeedView, error) {
	kv := map[string]string{"limit": strconv.Itoa(orDefault(limit, 6))}
	if cursor != "" {
		kv["cursor"] = cursor
	}
	body, err := c.GetRaw(ctx, Query(PathPersonalizedBlockOld, kv))
	if err != nil {
		return nil, err
	}
	var env envelope
	if err := json.Unmarshal(body, &env); err == nil && env.Code != 0 && env.Code != 200 {
		return nil, &APIError{Path: PathPersonalizedBlockOld, Code: env.Code, Msg: env.Msg}
	}
	var old OldFeedResult
	if err := json.Unmarshal(body, &old); err != nil {
		return nil, fmt.Errorf("decode feed: %w", err)
	}
	return &FeedView{Total: len(old.Data), Old: old.Data}, nil
}

// Homepage 首页模块页（推荐流在服务端的编排入口，含 BANNER/推荐歌单/雷达等块）。
func (c *Client) Homepage(ctx context.Context, refresh bool) (*HomepageResult, error) {
	kv := map[string]string{"refresh": strconv.FormatBool(refresh)}
	var out HomepageResult
	if err := c.GetJSON(ctx, Query(PathHomepageBlockPage, kv), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SongDetail 批量歌曲详情。
//
// /api/v3/song/detail 不返回 hMusic/mMusic/lMusic/size 等音质字段，
// 因此这里并联调用 /api/song/music/detail/get 把音质信息回填，
// 使调用方拿到的 Song 可直接判定 Qualities()。
func (c *Client) SongDetail(ctx context.Context, ids []int64) (*SongDetailResult, error) {
	if len(ids) == 0 {
		return nil, fmt.Errorf("ids is required")
	}
	cJSON, err := json.Marshal(toIDObjects(ids))
	if err != nil {
		return nil, err
	}
	path := Query(PathSongDetailV3, map[string]string{"c": string(cJSON)})
	var out SongDetailResult
	if err := c.GetJSON(ctx, path, &out); err != nil {
		return nil, err
	}
	// 回填音质：批量详情不含 file 段，逐首补 music/detail。
	// 串行回填会让 20 首的歌单打满超时，这里限并发（上游对突发较敏感）。
	c.backfillMusicDetail(ctx, out.Songs)
	return &out, nil
}

// backfillMusicDetail 并发回填各档音质，最多 musicDetailWorkers 个在途。
// 失败的歌保持原样（qualities 会回落到 privilege.maxbr）。
func (c *Client) backfillMusicDetail(ctx context.Context, songs []Song) {
	const workers = 5
	if len(songs) == 0 {
		return
	}
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	for i := range songs {
		if songs[i].ID <= 0 {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int) {
			defer wg.Done()
			defer func() { <-sem }()
			md, err := c.SongMusicDetail(ctx, songs[idx].ID)
			if err == nil && md != nil {
				applyMusicDetail(&songs[idx], md)
			}
		}(i)
	}
	wg.Wait()
}

// applyMusicDetail 把 music/detail 的各档位写回 Song 的 hMusic/mMusic/lMusic/sq/hr。
func applyMusicDetail(s *Song, md *MusicDetailResult) {
	set := func(dst **AudioMeta, src *AudioMeta) {
		if src != nil && src.Size > 0 {
			*dst = src
		}
	}
	set(&s.LMusic, md.Data.L)
	set(&s.MMusic, md.Data.M)
	set(&s.HMusic, md.Data.H)
	set(&s.SqMusic, md.Data.Sq)
	set(&s.HrMusic, md.Data.Hr)
	if s.BMusic == nil {
		s.BMusic = md.Data.L
	}
}

// SongMusicDetail 单曲音频元信息，返回各音质档的体积与码率。
func (c *Client) SongMusicDetail(ctx context.Context, songID int64) (*MusicDetailResult, error) {
	path := Query(PathSongMusicDetail, map[string]string{"songId": strconv.FormatInt(songID, 10)})
	var out MusicDetailResult
	if err := c.GetJSON(ctx, path, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SongPrivilege 版权与可播档位。
func (c *Client) SongPrivilege(ctx context.Context, ids []int64) (json.RawMessage, error) {
	cJSON, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	return c.rawJSON(ctx, Query(PathSongEnhancePrivilege, map[string]string{"ids": string(cJSON)}))
}

// SongURL 取播放地址（需 MUSIC_U 登录态）。
//
// 该接口明文 GET 返回 参数错误，必须走 weapi 加密 POST（实测）。
// level: standard / higher / exhigh / lossless / hires。
func (c *Client) SongURL(ctx context.Context, songID int64, level string) (json.RawMessage, error) {
	if level == "" {
		level = "exhigh"
	}
	payload := map[string]any{
		"ids":        fmt.Sprintf("[%d]", songID),
		"level":      level,
		"encodeType": "flac",
	}
	body, err := c.PostWeapi(ctx, PathSongEnhancePlayerURL, payload)
	if err != nil {
		return nil, err
	}
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.Unmarshal(body, &env); err == nil && env.Code != 0 && env.Code != 200 {
		return nil, &APIError{Path: PathSongEnhancePlayerURL, Code: env.Code, Msg: env.Msg}
	}
	return json.RawMessage(body), nil
}

// SearchSongs 搜索歌曲。
//
// 走 /api/v1/search/get（明文可用）；/api/search/song/list/page 裸调 400，
// 需 weapi 加密体，故不作为默认路径。
func (c *Client) SearchSongs(ctx context.Context, keyword string, limit, offset int) (json.RawMessage, error) {
	if keyword == "" {
		return nil, fmt.Errorf("keyword is required")
	}
	kv := map[string]string{
		"s":      keyword,
		"type":   "1",
		"limit":  strconv.Itoa(orDefault(limit, 30)),
		"offset": strconv.Itoa(offset),
	}
	return c.rawJSON(ctx, Query(PathSearchGet, kv))
}

// Wiki 歌曲百科。
//
// 客户端不存在独立的百科 JSON 接口：播放页的 songWiki 入口（blockCode=songWiki,
// uniqueKey=correlation）点击后由 utils/ml.f(oldUrl, wikiExtInfo) 拼接出 baikeUrl，
// 最终打开 /st/song/wiki?songId=xxx 这个 SPA 页面。
//
// 因此这里返回页面地址与约定字段；needHTML=true 时附带页面源码。
func (c *Client) Wiki(ctx context.Context, songID int64, needHTML bool) (*WikiEntry, error) {
	if songID <= 0 {
		return nil, fmt.Errorf("songID is required")
	}
	id := strconv.FormatInt(songID, 10)
	entry := &WikiEntry{
		SongID:     id,
		PageURL:    WikiPageURL(id),
		BlockCode:  "songWiki",
		ExtInfoKey: WikiExtInfoKey,
	}
	if !needHTML {
		return entry, nil
	}
	body, err := c.GetRaw(ctx, Query(PathWikiPage, map[string]string{"songId": id}))
	if err != nil {
		return nil, err
	}
	entry.HTML = string(body)
	entry.HTTPBytes = len(body)
	return entry, nil
}

// SearchSongsTyped 搜索歌曲并解析成统一 Song 模型。
//
// 上游 /api/v1/search/get 返回 {result:{songs:[...],songCount:n}}，
// 字段是旧的 artists/album 风格；这里解成 Song（ArtistsOf/AlbumOf 已做归一化）。
func (c *Client) SearchSongsTyped(ctx context.Context, keyword string, limit, offset int) (*SearchSongResult, error) {
	if keyword == "" {
		return nil, fmt.Errorf("keyword is required")
	}
	kv := map[string]string{
		"s":      keyword,
		"type":   "1",
		"limit":  strconv.Itoa(orDefault(limit, 30)),
		"offset": strconv.Itoa(offset),
	}
	var out SearchSongResult
	if err := c.GetJSON(ctx, Query(PathSearchGet, kv), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SearchSongResult 是 /api/v1/search/get 的归一化结构。
type SearchSongResult struct {
	Code   int `json:"code"`
	Result struct {
		Songs     []Song `json:"songs"`
		SongCount int    `json:"songCount"`
		HasMore   bool   `json:"hasMore"`
	} `json:"result"`
}

func (c *Client) rawJSON(ctx context.Context, path string) (json.RawMessage, error) {
	body, err := c.GetRaw(ctx, path)
	if err != nil {
		return nil, err
	}
	// 上游偶发返回拼接的重复 JSON（如 {"code":400}{"code":400}），
	// 直接透传会让外层 json.Encoder 编码失败并写出空响应，这里先校验。
	if !json.Valid(body) {
		return nil, fmt.Errorf("invalid json from upstream (%d bytes): %s", len(body), snippet(body))
	}
	var env envelope
	if err := json.Unmarshal(body, &env); err == nil {
		if env.Code != 0 && env.Code != 200 {
			return nil, &APIError{Path: path, Code: env.Code, Msg: env.Msg}
		}
	}
	return json.RawMessage(body), nil
}

func toIDObjects(ids []int64) []map[string]int64 {
	out := make([]map[string]int64, 0, len(ids))
	for _, id := range ids {
		out = append(out, map[string]int64{"id": id})
	}
	return out
}

func orDefault(v, def int) int {
	if v <= 0 {
		return def
	}
	return v
}
