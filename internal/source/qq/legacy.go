package qq

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// legacy vkey 通道（真实可播的 QQ 播放地址）
// ---------------------------------------------------------------------------
//
// 逆向依据（2026-12-23 实测，详见 C:\逆向\QQ音乐无限推荐流逆向报告.md）：
//   - web 通道 music.vkey.GetEVkey 恒 104003，拿不到地址；
//   - legacy 通道 vkey.GetVkeyServer / CgiGetVkey 配一组独立的 android 风格 comm
//     （数值字段为数字、authst 为空、tmeLoginType="0"、loginMode=1）可用，复用
//     现有票据 comm 会 500003；
//   - 决定性坑：filename 必须用 file.media_mid（如 M500<media_mid>.mp3），用歌曲
//     mid 拼出来的 filename 上游照样回 purl，但 CDN 一律 404；
//   - 免费歌只有 M500(128k mp3) / C400(AAC) 能取，M800/无损对免费票据 104003。

const (
	moduleVkeyLegacy = "vkey.GetVkeyServer"
	methodLegacyVkey = "CgiGetVkey"

	legacyAppVersion = 1509000183
)

type legacyComm struct {
	CT           int    `json:"ct"`
	CV           int    `json:"cv"`
	V            int    `json:"v"`
	Os           string `json:"os"`
	Adtype       int    `json:"adtype"`
	Uin          string `json:"uin"`
	Format       string `json:"format"`
	InCharset    string `json:"inCharset"`
	OutCharset   string `json:"outCharset"`
	Notice       int    `json:"notice"`
	Platform     string `json:"platform"`
	Needpay      int    `json:"needpay"`
	Photocache   int    `json:"photocache"`
	Authst       string `json:"authst"`
	TmeAppID     string `json:"tmeAppID"`
	UID          string `json:"uid"`
	TmeLoginType string `json:"tmeLoginType"`
	LoginMode    int    `json:"loginMode"`
}

func defaultLegacyComm(uin string) legacyComm {
	return legacyComm{
		CT: 24, CV: 0, V: legacyAppVersion, Os: "android", Adtype: 0, Uin: uin,
		Format: "json", InCharset: "utf-8", OutCharset: "utf-8", Notice: 0,
		Platform: "yqq.json", Needpay: 0, Photocache: 1, Authst: "",
		TmeAppID: "qqmusic", UID: "", TmeLoginType: "0", LoginMode: 1,
	}
}

type legacyVkeyPair struct {
	Mid      string
	Filename string
}

type legacyVkeyResult struct {
	Mid    string
	Purl   string
	Vkey   string
	Result int
	// URL 是 sip[0] + purl 拼好的完整地址（上游没给 purl 时为空）。
	URL string
}

// legacyVkeyMulti 一次请求多个 mid（songmid[] + filename[]），返回顺序与入参对齐。
func (s *server) legacyVkeyMulti(ctx context.Context, cookieStr, uin, guid string, pairs []legacyVkeyPair) ([]legacyVkeyResult, error) {
	if len(pairs) == 0 {
		return nil, fmt.Errorf("legacy vkey: no songs")
	}
	songmid := make([]string, 0, len(pairs))
	filenames := make([]string, 0, len(pairs))
	songtypes := make([]int, 0, len(pairs))
	for _, p := range pairs {
		if strings.TrimSpace(p.Mid) == "" {
			continue
		}
		fn := p.Filename
		if fn == "" {
			fn = "M500" + p.Mid + ".mp3"
		}
		songmid = append(songmid, p.Mid)
		filenames = append(filenames, fn)
		songtypes = append(songtypes, 0)
	}
	if len(songmid) == 0 {
		return nil, fmt.Errorf("legacy vkey: no valid mid")
	}
	if uin == "" {
		uin = "0"
	}
	payload, err := json.Marshal(map[string]any{
		"comm": defaultLegacyComm(uin),
		"req_0": map[string]any{
			"module": moduleVkeyLegacy,
			"method": methodLegacyVkey,
			"param": map[string]any{
				"guid":      guid,
				"songmid":   songmid,
				"songtype":  songtypes,
				"uin":       uin,
				"loginflag": 1,
				"platform":  "20",
				"filename":  filenames,
			},
		},
	})
	if err != nil {
		return nil, err
	}
	headers := map[string]string{
		"User-Agent":   uaIPhone,
		"Referer":      "http://y.qq.com",
		"Content-Type": "application/json",
	}
	setCookieHeader(headers, cookieStr)
	body, err := s.post(ctx, "https://u.y.qq.com/cgi-bin/musicu.fcg?format=json", payload, headers)
	if err != nil {
		return nil, err
	}
	root, ok := decodeObj(body)
	if !ok {
		return nil, errParse("legacy vkey json parse error")
	}
	if code := int(jint(root.get("code"))); code != 0 {
		return nil, fmt.Errorf("legacy vkey 拒绝（code=%d）", code)
	}
	req0 := jobj(root.get("req_0"))
	if code := int(jint(req0.get("code"))); code != 0 {
		return nil, fmt.Errorf("legacy vkey 业务错误（code=%d）", code)
	}
	data := jobj(req0.get("data"))
	sip := ""
	for _, iv := range jarr(data.get("sip")) {
		if host := strings.TrimSpace(jstr(iv)); host != "" {
			if !strings.HasSuffix(host, "/") {
				host += "/"
			}
			sip = host
			break
		}
	}
	if sip == "" {
		sip = "https://ws.stream.qqmusic.qq.com/"
	}
	infos := jarr(data.get("midurlinfo"))
	out := make([]legacyVkeyResult, 0, len(pairs))
	for i, p := range pairs {
		r := legacyVkeyResult{Mid: p.Mid}
		if i < len(infos) {
			info := jobj(infos[i])
			if v := jstr(info.get("songmid")); v != "" {
				r.Mid = v
			}
			r.Purl = strings.TrimSpace(jstr(info.get("purl")))
			r.Vkey = jstr(info.get("vkey"))
			r.Result = int(jint(info.get("result")))
			if r.Purl != "" {
				// sip[0] 是 http 网关，Android 9+ 默认禁明文，统一升 https（实测 206 可播）。
				r.URL = httpsURL(sip + strings.TrimLeft(r.Purl, "/"))
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// legacyProbeCandidates 是各音质请求走 legacy 通道的降级链（免费票据只有 128k/AAC 可取）。
func legacyProbeCandidates(quality string) []string {
	switch strings.ToLower(strings.TrimSpace(quality)) {
	case "flac", "lossless", "sq":
		return []string{"M800", "M500", "C400"}
	case "320", "320k", "high", "hq":
		return []string{"M800", "M500", "C400"}
	case "aac", "m4a":
		return []string{"C400", "C320", "M500"}
	default: // auto / 128 / unknown
		return []string{"M500", "M800", "C400"}
	}
}

// legacyDownloadURL 走 legacy vkey 通道取一个真正能播的地址（探测通过才返回）。
// mediaMid 必须是 file.media_mid；为空直接返回空串，由调用方回退旧通道。
func (s *server) legacyDownloadURL(ctx context.Context, cookieStr, songMID, mediaMid, quality string) string {
	mediaMid = strings.TrimSpace(mediaMid)
	if mediaMid == "" {
		return ""
	}
	prefixes := legacyProbeCandidates(quality)
	pairs := make([]legacyVkeyPair, 0, len(prefixes))
	for _, prefix := range prefixes {
		ext := qualityExt[prefix]
		if ext == "" {
			ext = "mp3"
		}
		pairs = append(pairs, legacyVkeyPair{Mid: songMID, Filename: prefix + mediaMid + "." + ext})
	}
	uin := normalizeQQUIN(cookieStr)
	res, err := s.legacyVkeyMulti(ctx, cookieStr, uin, randomDigits(), pairs)
	if err != nil || len(res) == 0 {
		return ""
	}
	tried := 0
	for _, r := range res {
		if r.URL == "" || r.Result != 0 {
			continue
		}
		tried++
		if s.probeAudioURLWithin(ctx, r.URL, 4*time.Second) {
			return r.URL
		}
		if tried >= 3 {
			break
		}
	}
	return ""
}

// singleSongMediaMidURL 单曲详情（无需票据），响应含 file.media_mid。
func singleSongMediaMidURL(mid string) string {
	return "https://c.y.qq.com/v8/fcg-bin/fcg_play_single_song.fcg?songmid=" + url.QueryEscape(mid) + "&format=json&tpl=eplayer"
}

func (s *server) rememberMediaMid(mid, mediaMid string) {
	mid = strings.TrimSpace(mid)
	mediaMid = strings.TrimSpace(mediaMid)
	if mid != "" && mediaMid != "" {
		s.mediaMid.Store(mid, mediaMid)
	}
}

func (s *server) cachedMediaMid(mid string) string {
	if v, ok := s.mediaMid.Load(strings.TrimSpace(mid)); ok {
		if str, _ := v.(string); str != "" {
			return str
		}
	}
	return ""
}

// resolveMediaMid 解析歌曲的真实文件 mid（file.media_mid），带进程内缓存。
func (s *server) resolveMediaMid(ctx context.Context, cookieStr, mid string) string {
	if cached := s.cachedMediaMid(mid); cached != "" {
		return cached
	}
	// 详情里的 media_mid 优先用同一个单曲接口查一次。
	headers := map[string]string{
		"User-Agent": uaIPhone,
		"Referer":    "http://m.y.qq.com",
	}
	setCookieHeader(headers, cookieStr)
	body, err := s.get(ctx, singleSongMediaMidURL(mid), headers)
	if err != nil {
		return ""
	}
	resp, ok := decodeObj(body)
	if !ok {
		return ""
	}
	for _, iv := range jarr(resp.get("data")) {
		item := jobj(iv)
		file := jobj(item.get("file"))
		if mm := strings.TrimSpace(jstr(file.get("media_mid"))); mm != "" {
			s.rememberMediaMid(mid, mm)
			return mm
		}
	}
	return ""
}
