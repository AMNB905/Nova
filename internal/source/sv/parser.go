package sv

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"ammusic/internal/upstream"
)

// This file ports sv/sv_parser.php. The parser keeps the same lazily fetched,
// process-wide ttwid / buvid3 values as the PHP statics, guarded by a mutex so
// concurrent parses stay safe.
type parser struct {
	up *upstream.Client

	biliCookie string // optional B 站 cookie (empty: index.php builds SvParser())
	dyCookie   string // optional 抖音 cookie (empty for the same reason)

	mu       sync.Mutex
	ttwid    string
	ttwidOK  bool
	buvid3   string
	buvid3OK bool
}

var (
	reShareURL = regexp.MustCompile(`https?://[^\s\p{Han}"'<>]+`)
	reRouter   = regexp.MustCompile(`(?s)window\._ROUTER_DATA\s*=\s*(.*?)</script>`)
	reInitSt   = regexp.MustCompile(`(?s)window\.INIT_STATE\s*=\s*(.*?)</script>`)
	reAweme    = regexp.MustCompile(`(?:video|note|share/video|share/note|share/slides)/(\d{15,})`)
	reModal    = regexp.MustCompile(`modal_id=(\d{15,})`)
	rePhoto    = regexp.MustCompile(`(?:short-video|long-video|photo|fw/photo|fw/long-video)/([0-9A-Za-z_-]{8,})`)
	reBV       = regexp.MustCompile(`(BV[0-9A-Za-z]{10})`)
	reAV       = regexp.MustCompile(`(?i)av(\d+)`)
	reTTWID    = regexp.MustCompile(`ttwid=([^;"']+)`)
)

// extractURL pulls the first link out of a share blurb.
func extractURL(text string) string {
	m := reShareURL.FindStringSubmatch(text)
	if m == nil {
		return ""
	}
	return strings.TrimRight(m[0], "，,。.、）)】]")
}

// detect returns douyin|kuaishou|bilibili or "".
func detect(text string) string {
	t := strings.ToLower(text)
	switch {
	case strings.Contains(t, "douyin.com"), strings.Contains(t, "iesdouyin"),
		strings.Contains(t, "snssdk"), strings.Contains(t, "amemv"):
		return "douyin"
	case strings.Contains(t, "kuaishou.com"), strings.Contains(t, "gifshow.com"),
		strings.Contains(t, "chenzhongtech"), strings.Contains(t, "kwai.com"):
		return "kuaishou"
	case strings.Contains(t, "bilibili.com"), strings.Contains(t, "b23.tv"),
		strings.Contains(t, "acg.tv"):
		return "bilibili"
	}
	return ""
}

// firstElemField returns list[0][field] as a string ("" when absent).
func firstElemField(root any, listKey, field string) string {
	l := mlist(root, listKey)
	if len(l) == 0 {
		return ""
	}
	return asString(mget(l[0], field))
}

// ------------------------------------------------------------------ 抖音

// ttwidValue fetches (and caches on success, like the PHP static) an anonymous
// ttwid. The registration endpoint answers with a Set-Cookie header.
func (p *parser) ttwidValue(ctx context.Context) string {
	p.mu.Lock()
	if p.ttwidOK {
		v := p.ttwid
		p.mu.Unlock()
		return v
	}
	p.mu.Unlock()

	payload := map[string]any{
		"region":        "cn",
		"aid":           1768,
		"needFid":       false,
		"service":       "www.ixigua.com",
		"migrate_info":  map[string]any{"ticket": "", "source": "node"},
		"cbUrlProtocol": "https",
		"union":         true,
	}
	body, _ := json.Marshal(payload)
	res, err := p.fetch(ctx, "https://ttwid.bytedance.com/ttwid/union/register/", nil, true, 20*time.Second, body)
	if err != nil {
		return ""
	}

	val := ""
	found := false
	// PHP inspects the last Set-Cookie line; scanning newest-first keeps that
	// behaviour while still tolerating extra cookies on the same response.
	for i := len(res.cookies) - 1; i >= 0 && !found; i-- {
		if m := reTTWID.FindStringSubmatch(res.cookies[i]); m != nil {
			val, found = m[1], true
		}
	}
	if !found {
		raw := ""
		if len(res.cookies) > 0 {
			raw = res.cookies[len(res.cookies)-1]
		}
		if raw == "" {
			raw = res.body
		}
		if m := reTTWID.FindStringSubmatch(raw); m != nil {
			val, found = m[1], true
		}
	}
	if found {
		p.mu.Lock()
		p.ttwid, p.ttwidOK = val, true
		p.mu.Unlock()
	}
	return val
}

// resetTTWID forces the next ttwidValue call to register again.
func (p *parser) resetTTWID() {
	p.mu.Lock()
	p.ttwid, p.ttwidOK = "", false
	p.mu.Unlock()
}

// dyMusic fetches the BGM detail (the share page music object has no play_url).
func (p *parser) dyMusic(ctx context.Context, musicID string) (map[string]any, error) {
	if musicID == "" {
		return map[string]any{}, nil
	}
	res, err := p.fetch(ctx, "https://aweme.snssdk.com/aweme/v1/music/detail/?music_id="+musicID, nil, true, 25*time.Second, nil)
	if err != nil {
		return nil, err
	}
	d := jsonDecode([]byte(res.body))
	mi := mobj(d, "music_info")
	if len(mi) == 0 {
		return map[string]any{}, nil
	}
	return map[string]any{
		"url":               firstString(mget(mi, "play_url", "url_list")),
		"is_original_sound": mget(mi, "is_original_sound"),
		"duration":          mget(mi, "duration"),
		"title":             asString(mget(mi, "title")),
		"author":            asString(mget(mi, "author")),
	}, nil
}

func (p *parser) douyin(ctx context.Context, text string) (map[string]any, error) {
	rawURL := extractURL(text)
	if rawURL == "" {
		rawURL = strings.TrimSpace(text)
	}
	awemeID := ""
	finalURL := rawURL

	if m := reAweme.FindStringSubmatch(rawURL); m != nil {
		awemeID = m[1]
	} else if m := reModal.FindStringSubmatch(rawURL); m != nil {
		awemeID = m[1]
	} else {
		res, err := p.fetch(ctx, rawURL, nil, false, 25*time.Second, nil)
		if err != nil {
			return nil, err
		}
		if loc := res.location(); loc != "" {
			finalURL = loc
		}
		if m := reAweme.FindStringSubmatch(finalURL); m != nil {
			awemeID = m[1]
		} else if m := reModal.FindStringSubmatch(finalURL); m != nil {
			awemeID = m[1]
		}
	}
	if awemeID == "" {
		return nil, fmt.Errorf("无法从抖音链接提取 aweme_id: %s", rawURL)
	}

	// 分享页偶发返回空 item_list（ttwid 失效/风控），换新 ttwid 重试
	var item map[string]any
	lastErr := ""
	for attempt := 0; attempt < 3 && item == nil; attempt++ {
		if attempt > 0 {
			p.resetTTWID() // 强制重新申请 ttwid
		}
		cookie := "ttwid=" + p.ttwidValue(ctx)
		if p.dyCookie != "" {
			cookie += "; " + p.dyCookie
		}
		res, err := p.fetch(ctx, "https://www.iesdouyin.com/share/video/"+awemeID,
			map[string]string{"Cookie": cookie}, true, 25*time.Second, nil)
		if err != nil {
			return nil, err
		}
		m := reRouter.FindStringSubmatch(res.body)
		if m == nil {
			lastErr = fmt.Sprintf("分享页没有 _ROUTER_DATA（HTTP %d，ttwid 可能失效）", res.status)
			continue
		}
		ld, order, ok := loaderDataOf(m[1])
		if !ok {
			lastErr = "_ROUTER_DATA 解析失败"
			continue
		}
		for _, k := range order {
			v, _ := ld[k].(map[string]any)
			if v == nil {
				continue
			}
			items := mlist(mget(v, "videoInfoRes"), "item_list")
			if len(items) == 0 {
				continue
			}
			if it, ok := items[0].(map[string]any); ok {
				item = it
				break
			}
		}
		if item == nil {
			lastErr = "item_list 为空（作品已删除 / 风控 / ttwid 失效）"
		}
	}
	if item == nil {
		return nil, fmt.Errorf("抖音解析失败：%s，已重试 3 次", lastErr)
	}

	video := mobj(item, "video")
	uri := ""
	if u := asString(mget(video, "play_addr", "uri")); u != "" {
		uri = u
	} else if u := firstElemField(video, "playAddr", "uri"); u != "" {
		uri = u
	}
	play := ""
	if uri != "" {
		// ratio=default 才是原画
		play = "https://aweme.snssdk.com/aweme/v1/play/?video_id=" + rawurlencode(uri) + "&ratio=default&line=0"
	} else if u := firstString(mget(video, "play_addr", "url_list")); u != "" {
		play = strings.ReplaceAll(u, "playwm", "play")
	}

	// 备用地址：按码率降序
	backup := []string{}
	if rates, ok := mget(video, "bit_rate").([]any); ok {
		sorted := make([]any, len(rates))
		copy(sorted, rates)
		sort.SliceStable(sorted, func(i, j int) bool {
			return asInt64(mget(sorted[i], "bit_rate")) > asInt64(mget(sorted[j], "bit_rate"))
		})
		for _, br := range sorted {
			for _, rawU := range mlist(br, "play_addr", "url_list") {
				u := strings.ReplaceAll(asString(rawU), "playwm", "play")
				if u == "" || u == play {
					continue
				}
				dup := false
				for _, seen := range backup {
					if seen == u {
						dup = true
						break
					}
				}
				if !dup {
					backup = append(backup, u)
				}
			}
		}
	}

	author := mobj(item, "author")
	music := mobj(item, "music")
	musicURL := firstString(mget(music, "play_url", "url_list"))
	musicDetail := map[string]any{}
	if musicURL == "" && truthy(mget(music, "mid")) {
		detail, err := p.dyMusic(ctx, asString(mget(music, "mid")))
		if err != nil {
			return nil, err
		}
		musicDetail = detail
		musicURL = asString(mget(detail, "url"))
	}

	images := []string{}
	for _, img := range mlist(item, "images") {
		if u := firstString(mget(img, "url_list")); u != "" {
			images = append(images, u)
		}
	}

	var dur any
	if d := mget(video, "duration"); d != nil {
		dur = d
		if f := asFloat(d); f >= 1000 {
			dur = math.Round(f/1000*100) / 100
		}
	}

	kind := "video"
	if len(images) > 0 {
		kind = "image"
	}
	like := any(0)
	if v := mget(item, "statistics", "digg_count"); v != nil {
		like = v
	}

	return map[string]any{
		"platform":    "douyin",
		"type":        kind,
		"title":       asString(mget(item, "desc")),
		"author":      asString(mget(author, "nickname")),
		"uid":         asString(mget(author, "sec_uid")),
		"avatar":      firstString(mget(author, "avatar_thumb", "url_list")),
		"cover":       firstString(mget(video, "cover", "url_list")),
		"url":         play,
		"video_id":    uri,
		"backup":      backup,
		"duration":    dur,
		"create_time": mget(item, "create_time"),
		"music": map[string]any{
			"title":             asString(mget(music, "title")),
			"author":            asString(mget(music, "author")),
			"url":               musicURL,
			"is_original_sound": mget(musicDetail, "is_original_sound"),
			"duration":          mget(musicDetail, "duration"),
			"note":              "抖音只提供 BGM 原声，不是视频完整音轨（音轨已混流进 MP4）",
		},
		"images":   images,
		"like":     like,
		"aweme_id": awemeID,
	}, nil
}

// ------------------------------------------------------------------ 快手

func (p *parser) kuaishou(ctx context.Context, text string) (map[string]any, error) {
	rawURL := extractURL(text)
	if rawURL == "" {
		rawURL = strings.TrimSpace(text)
	}
	photoID := ""
	if m := rePhoto.FindStringSubmatch(rawURL); m != nil {
		photoID = m[1]
	} else {
		res, err := p.fetch(ctx, rawURL, nil, false, 25*time.Second, nil)
		if err != nil {
			return nil, err
		}
		if m := rePhoto.FindStringSubmatch(res.location()); m != nil {
			photoID = m[1]
		}
	}
	if photoID == "" {
		return nil, fmt.Errorf("无法从快手链接提取 photoId: %s", rawURL)
	}

	// m.gifshow 分享页的 INIT_STATE 是合法 JSON，只有 key 做了 -1 位移；
	// 快手对匿名请求偶发返回不含 INIT_STATE 的壳页（风控降级），重试即可恢复
	var photo map[string]any
	lastErr := ""
	for attempt := 0; attempt < 3 && photo == nil; attempt++ {
		res, err := p.fetch(ctx, "https://m.gifshow.com/fw/photo/"+photoID, nil, true, 25*time.Second, nil)
		if err != nil {
			return nil, err
		}
		m := reInitSt.FindStringSubmatch(res.body)
		if m == nil {
			lastErr = fmt.Sprintf("分享页没有 INIT_STATE（HTTP %d，%d 字节，风控降级）", res.status, len(res.body))
			continue
		}
		raw := strings.TrimRight(strings.TrimSpace(m[1]), ";")
		state, order, ok := orderedOrEmpty(raw)
		if !ok {
			// 原版容错
			cleaned := strings.NewReplacer(
				`"{"err_msg":"launchApplication:fail"}"`, `"err_msg","launchApplication:fail"`,
				`"{"err_msg":"system:access_denied"}"`, `"err_msg","system:access_denied"`,
			).Replace(stripslashes(raw))
			state, order, ok = orderedOrEmpty(cleaned)
		}
		if !ok {
			lastErr = "INIT_STATE 解析失败"
			continue
		}
		for _, k := range order {
			if !strings.HasPrefix(k, "tusjoh") {
				continue
			}
			v, ok := state[k].(map[string]any)
			if !ok {
				continue
			}
			if ph, ok := v["photo"].(map[string]any); ok && len(ph) > 0 {
				photo = ph
				break
			}
		}
		if photo == nil {
			lastErr = "INIT_STATE 里没有 photo 节点"
		}
	}
	if photo == nil {
		return nil, fmt.Errorf("快手解析失败：%s，已重试 3 次", lastErr)
	}

	mv := urlValues(mlist(photo, "mainMvUrls"))
	cover := urlValues(mlist(photo, "coverUrls"))
	head := urlValues(mlist(photo, "headUrls"))

	music := map[string]any{}
	msrc := mobj(photo, "music")
	if len(msrc) == 0 {
		msrc = mobj(photo, "soundTrack")
	}
	if len(msrc) > 0 {
		musicCover := firstElemField(msrc, "imageUrls", "url")
		if musicCover == "" {
			musicCover = firstElemField(msrc, "avatarUrls", "url")
		}
		music = map[string]any{
			"title":  asString(mget(msrc, "name")),
			"author": asString(mget(msrc, "artist")),
			"cover":  musicCover,
			"url":    firstElemField(msrc, "audioUrls", "url"),
		}
	}
	if len(music) == 0 {
		single := mobj(photo, "ext_params", "single")
		if m := asString(mget(single, "music")); m != "" {
			cdn := firstElemField(single, "musicCdnList", "cdn")
			if cdn == "" {
				cdn = "txmov2.a.kwimgs.com"
			}
			music = map[string]any{"title": "", "author": "", "cover": "", "url": "https://" + cdn + m}
		}
	}

	// 图集
	images := []string{}
	atlas := mlist(photo, "ext_params", "atlas", "list")
	if len(atlas) > 0 {
		for _, p := range atlas {
			images = append(images, "http://tx2.a.yximgs.com/"+asString(p))
		}
	} else if len(mv) == 0 && len(cover) > 0 {
		images = []string{cover[0]}
	}

	ptype := asString(mget(photo, "photoType"))
	kind := "unknown"
	switch {
	case len(images) > 0:
		kind = "image"
	case len(mv) > 0 || ptype == "VIDEO":
		kind = "video"
	}

	backup := []string{}
	if len(mv) > 1 {
		backup = append(backup, mv[1:]...)
	}
	avatar := ""
	if len(head) > 0 {
		avatar = head[0]
	}
	coverURL := ""
	if len(cover) > 0 {
		coverURL = cover[0]
	}
	mediaURL := ""
	if len(mv) > 0 {
		mediaURL = mv[0]
	}
	uid := asString(mget(photo, "userId"))
	if uid == "" {
		uid = asString(mget(photo, "kwaiId"))
	}
	like := any(0)
	if v := mget(photo, "likeCount"); v != nil {
		like = v
	}

	music["note"] = "快手只提供作品原声/BGM，不是视频完整音轨（音轨已混流进 MP4）"

	return map[string]any{
		"platform":      "kuaishou",
		"type":          kind,
		"title":         asString(mget(photo, "caption")),
		"author":        asString(mget(photo, "userName")),
		"uid":           uid,
		"avatar":        avatar,
		"cover":         coverURL,
		"url":           mediaURL,
		"backup":        backup,
		"duration":      mget(photo, "duration"),
		"create_time":   mget(photo, "timestamp"),
		"music":         music,
		"images":        images,
		"like":          like,
		"width":         mget(photo, "width"),
		"height":        mget(photo, "height"),
		"photo_id":      photoID,
		"real_photo_id": mget(photo, "photoId"),
	}, nil
}

// urlValues maps [{"url": ...}, ...] to its non-empty urls.
func urlValues(list []any) []string {
	out := []string{}
	for _, x := range list {
		if u := asString(mget(x, "url")); u != "" {
			out = append(out, u)
		}
	}
	return out
}

// ------------------------------------------------------------------ B站

// buvid3Value fetches (and caches, even when empty, like the PHP static) the
// anonymous fingerprint B站 requires since 2024.
func (p *parser) buvid3Value(ctx context.Context) string {
	p.mu.Lock()
	if p.buvid3OK {
		v := p.buvid3
		p.mu.Unlock()
		return v
	}
	p.mu.Unlock()

	val := ""
	res, err := p.fetch(ctx, "https://api.bilibili.com/x/frontend/finger/spi",
		map[string]string{"User-Agent": uaPC}, true, 15*time.Second, nil)
	if err == nil {
		val = asString(mget(jsonDecode([]byte(res.body)), "data", "b_3"))
	}
	p.mu.Lock()
	p.buvid3, p.buvid3OK = val, true
	p.mu.Unlock()
	return val
}

// biliBvid resolves a BV number from a full link or a b23.tv short link.
func (p *parser) biliBvid(ctx context.Context, rawURL string) (string, error) {
	if m := reBV.FindStringSubmatch(rawURL); m != nil {
		return m[1], nil
	}
	if m := reAV.FindStringSubmatch(rawURL); m != nil {
		return "av" + m[1], nil
	}
	host := ""
	if u, err := url.Parse(rawURL); err == nil {
		host = u.Hostname()
	}
	if host == "b23.tv" || host == "bili2233.cn" {
		headers := map[string]string{
			"User-Agent": uaPC,
			"Cookie":     "buvid3=" + p.buvid3Value(ctx),
		}
		res, err := p.fetch(ctx, rawURL, headers, false, 25*time.Second, nil)
		if err != nil {
			return "", err
		}
		loc := res.location()
		if loc == "" {
			// 多跳：跟随一次
			res2, err := p.fetch(ctx, rawURL, headers, true, 25*time.Second, nil)
			if err != nil {
				return "", err
			}
			if m := reBV.FindStringSubmatch(res2.body); m != nil {
				return m[1], nil
			}
		}
		if m := reBV.FindStringSubmatch(loc); m != nil {
			return m[1], nil
		}
	}
	return "", nil
}

// biliAPI calls a B站 JSON API with the anonymous fingerprint cookie.
func (p *parser) biliAPI(ctx context.Context, apiURL string) (any, error) {
	headers := map[string]string{
		"User-Agent":   uaPC,
		"Referer":      "https://www.bilibili.com/",
		"Origin":       "https://www.bilibili.com",
		"Content-type": "application/json;charset=UTF-8",
	}
	ck := "buvid3=" + p.buvid3Value(ctx)
	if p.biliCookie != "" {
		ck += "; " + p.biliCookie
	}
	if strings.TrimSpace(ck) != "" {
		headers["Cookie"] = ck
	}
	res, err := p.fetch(ctx, apiURL, headers, true, 25*time.Second, nil)
	if err != nil {
		return nil, err
	}
	return jsonDecode([]byte(res.body)), nil
}

func (p *parser) bilibili(ctx context.Context, text string, withAudio bool) (map[string]any, error) {
	rawURL := extractURL(text)
	if rawURL == "" {
		rawURL = strings.TrimSpace(text)
	}
	bvid, err := p.biliBvid(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	if bvid == "" {
		return nil, fmt.Errorf("无法从 B 站链接提取 BV 号: %s", rawURL)
	}

	view, err := p.biliAPI(ctx, "https://api.bilibili.com/x/web-interface/view?bvid="+bvid)
	if err != nil {
		return nil, err
	}
	// A 412 lives here: the API answers {"code":-412,...} without data.
	viewMap, _ := view.(map[string]any)
	var vd map[string]any
	if viewMap != nil {
		if dv, exists := viewMap["data"]; exists && dv != nil {
			vd, _ = dv.(map[string]any)
			if vd == nil {
				vd = map[string]any{}
			}
		}
	}
	if vd == nil {
		return nil, fmt.Errorf("B站 view 接口失败: %s", bvid)
	}
	pages := mlist(vd, "pages")

	videos := []any{}
	audioList := []any{}
	firstURL := ""

	for idx, pageAny := range pages {
		page, _ := pageAny.(map[string]any)
		if page == nil {
			page = map[string]any{}
		}
		cid := asString(mget(page, "cid"))
		// fnval=16 -> DASH（含独立音轨）；不要带 platform=html5，否则强制单文件 MP4
		api := "https://api.bilibili.com/x/player/playurl?fnver=0&fnval=16&qn=112&bvid=" + bvid + "&cid=" + cid
		play, err := p.biliAPI(ctx, api)
		if err != nil {
			return nil, err
		}

		vURL := ""
		var dash map[string]any
		if pdata := mobj(play, "data"); pdata != nil {
			if u := firstElemField(pdata, "durl", "url"); u != "" {
				vURL = u
			}
			if d := mobj(pdata, "dash"); len(d) > 0 {
				dash = d
			}
		}

		// DASH 视频流：按 id(清晰度) 降序取最高
		dashVideos := []any{}
		for _, vAny := range mlist(dash, "video") {
			v := mobj(vAny)
			u := asString(mget(v, "baseUrl"))
			if u == "" {
				u = asString(mget(v, "base_url"))
			}
			if u == "" {
				continue
			}
			id := any(0)
			quality := ""
			if rawID := mget(v, "id"); rawID != nil {
				id = rawID
				quality = qnName(rawID)
			}
			dashVideos = append(dashVideos, map[string]any{
				"id":        id,
				"quality":   quality,
				"codec":     asString(mget(v, "codecs")),
				"bandwidth": valueOrZero(mget(v, "bandwidth")),
				"width":     mget(v, "width"),
				"height":    mget(v, "height"),
				"url":       u,
			})
		}
		sortByIntDesc(dashVideos, "id")

		// 音轨：dash.audio 里按带宽降序（30280=192K / 30232=132K / 30216=64K）
		audios := []any{}
		if withAudio {
			for _, aAny := range mlist(dash, "audio") {
				a := mobj(aAny)
				u := asString(mget(a, "baseUrl"))
				if u == "" {
					u = asString(mget(a, "base_url"))
				}
				if u == "" {
					continue
				}
				id := any(0)
				quality := ""
				if rawID := mget(a, "id"); rawID != nil {
					id = rawID
					quality = audioQnName(rawID)
				}
				audios = append(audios, map[string]any{
					"id":        id,
					"quality":   quality,
					"codec":     asString(mget(a, "codecs")),
					"mime":      asString(mget(a, "mimeType")),
					"bandwidth": valueOrZero(mget(a, "bandwidth")),
					"url":       u,
				})
			}
			sortByIntDesc(audios, "bandwidth")
		}
		if len(audios) > 0 {
			audioList = audios
		}

		if vURL == "" && len(dashVideos) > 0 {
			vURL = asString(mget(dashVideos[0], "url"))
		}
		if idx == 0 {
			firstURL = vURL
		}

		durationVal := any(0)
		durationFormat := ""
		if d := mget(page, "duration"); d != nil {
			durationVal = d
			durationFormat = gmdateHMS(asInt64(d) - 1)
		}
		item := map[string]any{
			"title":          asString(mget(page, "part")),
			"duration":       durationVal,
			"durationFormat": durationFormat,
			"accept":         acceptList(play),
			"url":            vURL,
			"index":          idx + 1,
			"cid":            mget(page, "cid"),
		}
		if len(dashVideos) > 0 {
			item["qualities"] = dashVideos
		}
		if len(audios) > 0 {
			item["audio"] = audios
			item["audio_url"] = asString(mget(audios[0], "url"))
		}
		videos = append(videos, item)
	}

	audioURL := ""
	if len(audioList) > 0 {
		audioURL = asString(mget(audioList[0], "url"))
	}
	infoDuration := any(0)
	if d := mget(vd, "duration"); d != nil {
		infoDuration = d
	}

	return map[string]any{
		"platform":    "bilibili",
		"type":        "video",
		"bvid":        bvid,
		"aid":         mget(vd, "aid"),
		"title":       asString(mget(vd, "title")),
		"author":      asString(mget(vd, "owner", "name")),
		"uid":         mget(vd, "owner", "mid"),
		"avatar":      asString(mget(vd, "owner", "face")),
		"cover":       asString(mget(vd, "pic")),
		"description": asString(mget(vd, "desc")),
		"duration":    infoDuration,
		"create_time": mget(vd, "pubdate"),
		"url":         firstURL,
		"videos":      videos,
		"totalVideos": len(videos),
		// 音轨（原项目完全没有）
		"audio":     audioList,
		"audio_url": audioURL,
		"has_audio": len(audioList) > 0,
	}, nil
}

func valueOrZero(v any) any {
	if v == nil {
		return 0
	}
	return v
}

func acceptList(play any) []any {
	if l := mlist(mget(play, "data"), "accept_description"); l != nil {
		return l
	}
	return []any{}
}

func sortByIntDesc(list []any, key string) {
	sort.SliceStable(list, func(i, j int) bool {
		return asInt64(mget(list[i], key)) > asInt64(mget(list[j], key))
	})
}

func gmdateHMS(secs int64) string {
	if secs < 0 {
		secs = 0
	}
	t := time.Unix(secs, 0).UTC()
	return fmt.Sprintf("%02d:%02d:%02d", t.Hour(), t.Minute(), t.Second())
}

var videoQnNames = map[int64]string{
	127: "8K", 126: "杜比视界", 125: "HDR", 120: "4K",
	116: "1080P60", 112: "1080P+", 80: "1080P", 74: "720P60",
	64: "720P", 32: "480P", 16: "360P", 6: "240P",
}

var audioQnNames = map[int64]string{
	30280: "192K", 30232: "132K", 30216: "64K", 30250: "杜比全景声", 30251: "Hi-Res",
}

func qnName(id any) string {
	n := asInt64(id)
	if name, ok := videoQnNames[n]; ok {
		return name
	}
	return "qn" + strconv.FormatInt(n, 10)
}

func audioQnName(id any) string {
	n := asInt64(id)
	if name, ok := audioQnNames[n]; ok {
		return name
	}
	return "aid" + strconv.FormatInt(n, 10)
}
