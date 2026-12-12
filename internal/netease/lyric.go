package netease

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
)

// Lyric 是一段歌词（LRC/KLYRIC/YRC 都是同一个外形）。
type Lyric struct {
	Version int    `json:"version"`
	Lyric   string `json:"lyric"`
}

// LyricResult 是歌词接口的归一化返回。
//
// 明文 /api/song/lyric 与加密 /weapi/song/lyric/v1 的外形一致，
// 区别只有逐字歌词 yrc：只有 v1 才返回。
type LyricResult struct {
	Code    int    `json:"code"`
	LRC     *Lyric `json:"lrc"`
	TLyric  *Lyric `json:"tlyric"`
	RomaLRC *Lyric `json:"romalrc"`
	KLyric  *Lyric `json:"klyric"`
	YRC     *Lyric `json:"yrc"`
}

// LyricText 便于调用方直接取值，nil 安全。
func (r *LyricResult) LyricText() string { return textOf(r.LRC) }
func (r *LyricResult) TransText() string { return textOf(r.TLyric) }
func (r *LyricResult) RomaText() string  { return textOf(r.RomaLRC) }
func (r *LyricResult) KText() string     { return textOf(r.KLyric) }
func (r *LyricResult) WordText() string  { return textOf(r.YRC) }

func textOf(l *Lyric) string {
	if l == nil {
		return ""
	}
	return l.Lyric
}

// Lyric 拉取歌词。
//
//	word=true  走 /weapi/song/lyric/v1（加密），额外返回逐字歌词 yrc；
//	word=false 走 /api/song/lyric（明文），返回 lrc/tlyric/romalrc/klyric。
//
// 实测（2026-12）：明文接口不带 MUSIC_U 也有 lrc，但翻译/逐字需要登录态；
// 逐字歌词只存在于 v1，明文 v1 返回 200 却不带 yrc。
func (c *Client) Lyric(ctx context.Context, songID int64, word bool) (*LyricResult, error) {
	if songID <= 0 {
		return nil, fmt.Errorf("songID is required")
	}
	if !word {
		path := Query(PathSongLyric, map[string]string{
			"id":  strconv.FormatInt(songID, 10),
			"lv":  "-1",
			"kv":  "-1",
			"tv":  "-1",
			"rv":  "-1",
			"yv":  "-1",
			"cp":  "false",
			"_nm": "l",
		})
		var out LyricResult
		if err := c.GetJSON(ctx, path, &out); err != nil {
			return nil, err
		}
		return &out, nil
	}
	body, err := c.PostWeapi(ctx, PathSongLyricV1, map[string]any{
		"id":  songID,
		"cp":  false,
		"tv":  0,
		"lv":  0,
		"rv":  0,
		"kv":  0,
		"yv":  0,
		"ytv": 0,
		"yrv": 0,
	})
	if err != nil {
		return nil, err
	}
	var out LyricResult
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decode lyric: %w", err)
	}
	if out.Code != 0 && out.Code != 200 {
		return nil, &APIError{Path: PathSongLyricV1, Code: out.Code, Msg: "lyric unavailable"}
	}
	return &out, nil
}
