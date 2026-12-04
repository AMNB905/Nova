// Package sv ports docroot/AMmusic/sv/index.php (with sv_parser.php): parse a
// Douyin / Kuaishou / Bilibili share link into a clip summary plus the audio
// track URL the client downloads and decodes itself.
package sv

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"ammusic/internal/cache"
	"ammusic/internal/config"
	"ammusic/internal/deps"
	"ammusic/internal/httpx"
	"ammusic/internal/security"
	"ammusic/internal/upstream"
)

const (
	svMaxInput   = 2048
	svRateLimit  = 12
	svRateWindow = 60 * time.Second
	svCacheTTL   = 600 * time.Second

	msgActionOnly  = "action 目前只支持 parse"
	msgEmptyURL    = "请把视频分享链接或整段分享文案粘进来"
	msgUnsupported = "暂不支持这个平台，目前支持抖音、快手、B 站"
	msgTooFrequent = "解析太频繁，歇一分钟再来"
	msgParsed      = "解析成功"
	msgFailPrefix  = "解析失败："
	msgShape       = "解析失败：返回结构异常"
)

// errShape reproduces the "解析失败：返回结构异常" branch.
var errShape = errors.New("返回结构异常")

type server struct {
	d   *deps.Deps
	cfg *config.Config
	p   *parser
}

// Register mounts the script where the PHP deployment serves it:
// `/sv/index.php`, plus `/sv/` through the directory index.
func Register(mux *http.ServeMux, d *deps.Deps) {
	if d == nil {
		d = &deps.Deps{}
	}
	cfg := d.Cfg
	if cfg == nil {
		cfg = config.Default()
	}
	up := d.Up
	if up == nil {
		up = upstream.New(cfg.Upstream)
	}
	s := &server{d: d, cfg: cfg, p: &parser{up: up}}
	mux.HandleFunc("/sv/index.php", s.handle)
	mux.HandleFunc("/sv/", s.handle)
}

type svResp struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data any    `json:"data"`
}

// svOut writes the module envelope with HTTP 200, like the PHP svOut/svFail.
func svOut(w http.ResponseWriter, code int, msg string, data any) {
	httpx.JSON(w, http.StatusOK, svResp{Code: code, Msg: msg, Data: data})
}

func (s *server) fail(w http.ResponseWriter, msg string) {
	svOut(w, -1, msg, nil)
}

type clipOut struct {
	Platform    string  `json:"platform"`
	Title       string  `json:"title"`
	Author      string  `json:"author"`
	Cover       string  `json:"cover"`
	Duration    float64 `json:"duration"`
	MusicTitle  string  `json:"musicTitle"`
	MusicAuthor string  `json:"musicAuthor"`
}

type audioOut struct {
	Clip            clipOut `json:"clip"`
	AudioURL        string  `json:"audioUrl"`
	AudioKind       string  `json:"audioKind"`
	Referer         string  `json:"referer"`
	FallbackURL     string  `json:"fallbackUrl"`
	FallbackKind    string  `json:"fallbackKind"`
	FallbackReferer string  `json:"fallbackReferer"`
}

func (s *server) handle(w http.ResponseWriter, r *http.Request) {
	if p := r.URL.Path; p != "/sv/index.php" && p != "/sv/" && p != "/sv" {
		httpx.Fail(w, http.StatusNotFound, "not found")
		return
	}

	// 只支持 action=parse，其它动作给同一条文案（鉴权之前判断，同 PHP）。
	action := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("action")))
	if action != "parse" {
		s.fail(w, msgActionOnly)
		return
	}

	if s.d.Guard == nil {
		security.Reject(w, &security.Result{Code: 401, Msg: "缺少设备凭证"})
		return
	}
	res := s.d.Guard.Verify(r, security.Options{Require: "device", Bucket: "sv:parse"})
	if res == nil || !res.OK {
		if res == nil {
			res = &security.Result{Code: 401, Msg: "缺少设备凭证"}
		}
		security.Reject(w, res)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()

	// 解析要访问外部站点，按设备+IP 限速（12 次 / 60 秒）。
	dev := res.Ctx.DeviceHash
	rateID := dev
	if rateID == "" {
		rateID = httpx.ClientIP(r)
	}
	if s.d.KV != nil {
		n, err := s.d.KV.SlidingWindow(ctx, "sec:rate:sv:"+"parse|"+rateID, time.Now(), svRateWindow)
		if err == nil && n > svRateLimit {
			s.strike(ctx, dev)
			security.Reject(w, &security.Result{Code: 429, Msg: msgTooFrequent})
			return
		}
	}

	raw := cleanInput(r.URL.Query().Get("url"))
	if raw == "" {
		s.fail(w, msgEmptyURL)
		return
	}

	platform := detect(raw)
	if platform == "" {
		s.fail(w, msgUnsupported)
		return
	}

	info, err := s.loadInfo(ctx, platform, raw)
	if err != nil {
		if errors.Is(err, errShape) {
			s.fail(w, msgShape)
		} else {
			s.fail(w, msgFailPrefix+err.Error())
		}
		return
	}

	s.out(w, info)
}

// cleanInput strips control characters, trims and truncates to 2048 bytes.
func cleanInput(v string) string {
	buf := make([]byte, 0, len(v))
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c < 0x20 || c == 0x7f {
			continue
		}
		buf = append(buf, c)
	}
	out := strings.Trim(string(buf), " \t\n\r\x00\x0B")
	if len(out) > svMaxInput {
		out = out[:svMaxInput]
		for len(out) > 0 && !utf8.ValidString(out) {
			out = out[:len(out)-1]
		}
	}
	return out
}

// strike mirrors sec_strike('sv:'.$dev) after a rate-limit hit.
func (s *server) strike(ctx context.Context, dev string) {
	strikes := 5
	ban := 900
	if s.cfg != nil {
		if s.cfg.Security.RateStrikes > 0 {
			strikes = s.cfg.Security.RateStrikes
		}
		if s.cfg.Security.BanSeconds > 0 {
			ban = s.cfg.Security.BanSeconds
		}
	}
	n, err := s.d.KV.Incr(ctx, "sec:strike:sv:"+dev, time.Hour)
	if err != nil {
		return
	}
	if n >= int64(strikes) {
		_ = s.d.KV.Set(ctx, "sec:ban:sv:"+dev,
			strconv.FormatInt(time.Now().Unix()+int64(ban), 10), time.Duration(ban)*time.Second)
	}
}

func infoKey(platform, raw string) string {
	sum := md5.Sum([]byte(platform + "|" + raw))
	return "sv:info:" + hex.EncodeToString(sum[:])
}

// loadInfo serves from the 600s KV cache (same shape the parser returns) and
// otherwise parses, caching on success.
func (s *server) loadInfo(ctx context.Context, platform, raw string) (map[string]any, error) {
	key := infoKey(platform, raw)
	if s.d.KV != nil {
		v, err := s.d.KV.Get(ctx, key)
		if err == nil && v != "" {
			if info, ok := jsonDecode([]byte(v)).(map[string]any); ok && len(info) > 0 {
				return info, nil
			}
		} else if err != nil && !errors.Is(err, cache.ErrNotFound) {
			// Cache unavailable: parse anyway (PHP also ignores write failures).
		}
	}

	var (
		info map[string]any
		err  error
	)
	switch platform {
	case "douyin":
		info, err = s.p.douyin(ctx, raw)
	case "kuaishou":
		info, err = s.p.kuaishou(ctx, raw)
	case "bilibili":
		info, err = s.p.bilibili(ctx, raw, true)
	default:
		return nil, errShape
	}
	if err != nil {
		return nil, err
	}
	if info == nil {
		return nil, errShape
	}
	if s.d.KV != nil {
		if body, mErr := json.Marshal(info); mErr == nil {
			_ = s.d.KV.Set(ctx, key, string(body), svCacheTTL)
		}
	}
	return info, nil
}

func (s *server) out(w http.ResponseWriter, info map[string]any) {
	music := mobj(info, "music")
	audio := pickAudio(info)
	svOut(w, 0, msgParsed, audioOut{
		Clip: clipOut{
			Platform:    asString(mget(info, "platform")),
			Title:       asString(mget(info, "title")),
			Author:      asString(mget(info, "author")),
			Cover:       asString(mget(info, "cover")),
			Duration:    asFloat(mget(info, "duration")),
			MusicTitle:  asString(mget(music, "title")),
			MusicAuthor: asString(mget(music, "author")),
		},
		AudioURL:        audio.AudioURL,
		AudioKind:       audio.AudioKind,
		Referer:         audio.Referer,
		FallbackURL:     audio.FallbackURL,
		FallbackKind:    audio.FallbackKind,
		FallbackReferer: audio.FallbackReferer,
	})
}

// pickAudio is svPickAudio(): B站 DASH track when available, otherwise the
// BGM/original sound, with the muxed MP4 as fallback.
func pickAudio(info map[string]any) audioOut {
	platform := asString(mget(info, "platform"))
	mix := asString(mget(info, "url"))
	mixReferer := ""
	if platform == "bilibili" {
		mixReferer = "https://www.bilibili.com/"
	}

	if platform == "bilibili" {
		if au := asString(mget(info, "audio_url")); au != "" {
			q := "dash"
			if l := mlist(info, "audio"); len(l) > 0 {
				if v := asString(mget(l[0], "quality")); v != "" {
					q = v
				}
			}
			fallback := ""
			if mix != au {
				fallback = mix
			}
			fbKind := ""
			if mix != "" {
				fbKind = "mix/mp4"
			}
			return audioOut{
				AudioURL:        au,
				AudioKind:       "audio/" + q,
				Referer:         "https://www.bilibili.com/",
				FallbackURL:     fallback,
				FallbackKind:    fbKind,
				FallbackReferer: mixReferer,
			}
		}
		if mix != "" {
			return audioOut{AudioURL: mix, AudioKind: "mix/mp4", Referer: mixReferer}
		}
		return audioOut{}
	}

	// 抖音/快手：BGM 原声可能为空（作者换了音乐/纯混音），那就直接用混流 MP4 的音轨。
	if mu := asString(mget(info, "music", "url")); mu != "" {
		fbKind := ""
		if mix != "" {
			fbKind = "mix/mp4"
		}
		return audioOut{
			AudioURL:     mu,
			AudioKind:    "music/bgm",
			FallbackURL:  mix,
			FallbackKind: fbKind,
		}
	}
	if mix != "" {
		return audioOut{AudioURL: mix, AudioKind: "mix/mp4"}
	}
	return audioOut{}
}
