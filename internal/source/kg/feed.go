package kg

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"ammusic/internal/httpx"
	"ammusic/internal/recofeed"
)

// ---------------------------------------------------------------------------
// 刷歌推荐流（酷狗）
// ---------------------------------------------------------------------------
//
// 逆向依据（2026-12 实测，详见 C:\逆向\酷狗推荐流接口逆向报告.md）：
//   - POST gateway.kugou.com/homediscoverrec/v1/client/home_discover_rec?module_key=home_discover
//     签名网关 + 空 JSON body，data.song_info_list[] 给 10 首按人推荐歌，每次调用换一批；
//   - POST /everydayrec.service/v2/everyday_style_recommend?tagids=S14
//     data.song_list[] 给 24~30 首风格/语种/心情/场景推荐；
//   - 所有 POST 必须带 JSON body（空对象也要发 "{}"）且 body 参与签名；
//     tagids / module_key 必须放 query；
//   - 免费可播判定：privilege&2 != 0 → VIP/付费（trackercdn status=2）；privilege∈{0,8}
//     → trackercdn status=1（128k MP3 可直接播）。

const (
	kgFeedDiscoverPath = "/homediscoverrec/v1/client/home_discover_rec"
	kgFeedStylePath    = "/everydayrec.service/v2/everyday_style_recommend"

	kgFeedMaxRounds   = 3
	kgFeedVerifyCap   = 24
	kgFeedVerifyWork  = 6
	kgFeedMaxLimit    = 12
	kgFeedRequestLife = 25 * time.Second
)

var (
	kgFeedGatewayBase = "https://gateway.kugou.com"
	kgTrackerCdnBase  = "http://trackercdn.kugou.com"
	kgFeedModules     = []string{"home_discover", "guess_you_like", "fm", "song_recommend"}
	kgFeedStyleTags   = []string{"S14", "S15", "L1", "M1", "C1", "S3", "S4", "S5", "S2", "S10"}
	// 风格 / 语种 / 心情 / 场景标签白名单：与 everyday_style_recommend 支持的 tagids 一致。
	kgThemeTags = map[string]struct{}{
		"S14": {}, "S15": {}, "S16": {}, "S17": {}, "S18": {}, "S19": {}, "S9": {},
		"S2": {}, "S3": {}, "S10": {}, "S4": {}, "S11": {}, "S5": {}, "S7": {},
		"S20": {}, "S12": {}, "S6": {}, "S8": {},
		"L1": {}, "L2": {}, "L5": {}, "L4": {}, "L3": {}, "L11": {},
		"M1": {}, "M3": {}, "M4": {}, "M5": {}, "M6": {}, "M7": {},
		"C1": {}, "C5": {}, "C6": {}, "C7": {}, "C8": {}, "C9": {},
	}
)

func isKugouThemeTag(tag string) bool {
	_, ok := kgThemeTags[strings.ToUpper(strings.TrimSpace(tag))]
	return ok
}

type kgFeedRawSong struct {
	SongName      string          `json:"songname"`
	AuthorName    string          `json:"author_name"`
	AlbumName     string          `json:"album_name"`
	AlbumCover    string          `json:"album_cover"`
	SizableCover  string          `json:"sizable_cover"`
	Filename      string          `json:"filename"`
	Hash          string          `json:"hash"`
	Hash128       string          `json:"hash_128"`
	MixSongID     flexString      `json:"mixsongid"`
	AudioID       flexString      `json:"audio_id"`
	AlbumID       flexString      `json:"album_id"`
	AlbumAudioID  flexString      `json:"album_audio_id"`
	OriAlbumID    flexString      `json:"ori_album_id"`
	TimeLength    flexInt         `json:"time_length"`
	TimeLength128 flexInt         `json:"timelength_128"`
	Privilege     flexInt         `json:"privilege"`
	SingerInfo    json.RawMessage `json:"singerinfo"`
}

type kgFeedCandidate struct {
	Hash       string
	Title      string
	Artist     string
	Album      string
	Cover      string
	DurationMS int64
	AlbumAudio string
	AlbumID    string
}

func (r kgFeedRawSong) candidate() (kgFeedCandidate, bool) {
	hash := strings.ToUpper(firstNonEmpty(strings.TrimSpace(r.Hash128), strings.TrimSpace(r.Hash)))
	if hash == "" {
		return kgFeedCandidate{}, false
	}
	// VIP/付费曲目没有免费地址，直接跳过。
	if int(r.Privilege)&2 != 0 {
		return kgFeedCandidate{}, false
	}
	title := strings.TrimSpace(r.SongName)
	if title == "" {
		title = strings.TrimSpace(r.Filename)
	}
	if title == "" {
		return kgFeedCandidate{}, false
	}
	artist := strings.TrimSpace(r.AuthorName)
	if artist == "" {
		artist = joinKugouSingers(r.SingerInfo)
	}
	cover := kugouHDArtwork(firstNonEmpty(r.SizableCover, r.AlbumCover))
	dur := int64(r.TimeLength128)
	if dur <= 0 || dur < 10000 {
		dur = normalizeKugouDurationMs(int64(r.TimeLength))
	}
	albumAudio := firstNonEmpty(strings.TrimSpace(string(r.AlbumAudioID)), strings.TrimSpace(string(r.MixSongID)), strings.TrimSpace(string(r.AudioID)))
	albumID := firstNonEmpty(strings.TrimSpace(string(r.OriAlbumID)), strings.TrimSpace(string(r.AlbumID)))
	return kgFeedCandidate{
		Hash:       hash,
		Title:      title,
		Artist:     artist,
		Album:      strings.TrimSpace(r.AlbumName),
		Cover:      cover,
		DurationMS: dur,
		AlbumAudio: albumAudio,
		AlbumID:    albumID,
	}, true
}

func joinKugouSingers(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var list []struct {
		Name        string `json:"name"`
		SingerName  string `json:"singername"`
		AuthorName  string `json:"author_name"`
		AuthorNames string `json:"author_names"`
	}
	if err := json.Unmarshal(raw, &list); err == nil && len(list) > 0 {
		names := make([]string, 0, len(list))
		for _, it := range list {
			if n := strings.TrimSpace(firstNonEmpty(it.Name, it.SingerName, it.AuthorName, it.AuthorNames)); n != "" {
				names = append(names, n)
			}
		}
		if len(names) > 0 {
			return strings.Join(names, "、")
		}
	}
	var obj struct {
		Name        string `json:"name"`
		SingerName  string `json:"singername"`
		AuthorName  string `json:"author_name"`
		AuthorNames string `json:"author_names"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		return strings.TrimSpace(firstNonEmpty(obj.Name, obj.SingerName, obj.AuthorName, obj.AuthorNames))
	}
	return ""
}

func normalizeKugouDurationMs(v int64) int64 {
	if v <= 0 {
		return 0
	}
	if v > 10000 {
		return v
	}
	return v * 1000
}

// handleFeed 是 GET /kugou/api/feed 与 /kg/api/feed（标准版/概念版统一入口）。
func (s *service) handleFeed(ctx context.Context, cookie string, r *http.Request) (map[string]any, error) {
	limit := recofeed.ParseLimit(r, 6, kgFeedMaxLimit)
	session := recofeed.ParseSession(r)
	playedRaw := recofeed.ParsePlayed(httpx.Q(r, "played"))
	played := make(map[string]struct{}, len(playedRaw))
	for id := range playedRaw {
		// played 传回来的是 App 的合成 id：hash-albumAudioId-albumId，取第一段当 hash。
		if hash := strings.ToUpper(strings.TrimSpace(strings.SplitN(id, "-", 2)[0])); hash != "" {
			played[hash] = struct{}{}
		}
	}

	seen := make(map[string]struct{}, 64)
	for h := range played {
		seen[h] = struct{}{}
	}
	items := make([]Song, 0, limit)
	var lastErr error

	for round := 0; round < kgFeedMaxRounds && len(items) < limit; round++ {
		cands, err := s.collectKugouFeedCandidates(ctx, cookie, round, seen)
		if err != nil {
			lastErr = err
		}
		if len(cands) == 0 {
			continue
		}
		playable := s.verifyKugouFeedPlayable(ctx, cands)
		for _, c := range playable {
			if len(items) >= limit {
				break
			}
			items = append(items, kgFeedSongFromCandidate(c))
		}
	}
	if len(items) == 0 && lastErr != nil {
		return nil, lastErr
	}
	return recofeed.Response("kugou", items, session, session+1), nil
}

// handleTheme 是 GET /kugou/api/theme 与 /kg/api/theme：
// 按风格 / 语种 / 心情 / 场景标签取一批可播放的个性化主题推荐歌曲。
func (s *service) handleTheme(ctx context.Context, cookie string, r *http.Request) (map[string]any, error) {
	tag := strings.ToUpper(strings.TrimSpace(httpx.Q(r, "tag")))
	if !isKugouThemeTag(tag) {
		return nil, fmt.Errorf("缺少或无效的 tag 参数")
	}
	limit := recofeed.ParseLimit(r, 8, kgFeedMaxLimit)
	session := recofeed.ParseSession(r)
	playedRaw := recofeed.ParsePlayed(httpx.Q(r, "played"))
	seen := make(map[string]struct{}, 64)
	for id := range playedRaw {
		if hash := strings.ToUpper(strings.TrimSpace(strings.SplitN(id, "-", 2)[0])); hash != "" {
			seen[hash] = struct{}{}
		}
	}
	cands, err := s.collectKugouThemeCandidates(ctx, cookie, tag, seen)
	if err != nil && len(cands) == 0 {
		return nil, err
	}
	// 主题标签的免费可播率偏低，扩大候选池（主题标签 + 发现流 + 两个兜底风格）后再验证。
	playable := s.verifyKugouFeedPlayableN(ctx, cands, 54)
	items := make([]Song, 0, limit)
	for _, c := range playable {
		if len(items) >= limit {
			break
		}
		items = append(items, kgFeedSongFromCandidate(c))
	}
	return recofeed.Response("kugou", items, session, session+1), nil
}

func (s *service) collectKugouThemeCandidates(ctx context.Context, cookie, tag string, seen map[string]struct{}) ([]kgFeedCandidate, error) {
	type fetchTask struct {
		name  string
		path  string
		extra map[string]string
		key   string
	}
	// 主题专属标签优先；不足时用发现流与两个通用风格标签补量，保证每次都能凑出一架歌。
	seed := 0
	for _, r := range tag {
		seed += int(r)
	}
	tagA := kgFeedStyleTags[seed%len(kgFeedStyleTags)]
	tagB := kgFeedStyleTags[(seed+3)%len(kgFeedStyleTags)]
	tasks := []fetchTask{
		{"primary:" + tag, kgFeedStylePath, map[string]string{"tagids": tag}, "song_list"},
		{"discover:guess_you_like", kgFeedDiscoverPath, map[string]string{"module_key": "guess_you_like"}, "song_info_list"},
		{"discover:home_discover", kgFeedDiscoverPath, map[string]string{"module_key": "home_discover"}, "song_info_list"},
		{"fill:" + tagA, kgFeedStylePath, map[string]string{"tagids": tagA}, "song_list"},
		{"fill:" + tagB, kgFeedStylePath, map[string]string{"tagids": tagB}, "song_list"},
	}
	type taskResult struct {
		name  string
		songs []kgFeedRawSong
		err   error
	}
	rctx, cancel := context.WithTimeout(ctx, s.feedRoundTimeout())
	defer cancel()
	ch := make(chan taskResult, len(tasks))
	for _, t := range tasks {
		go func(t fetchTask) {
			songs, err := s.kugouFeedFetch(rctx, cookie, t.path, t.extra, t.key)
			ch <- taskResult{name: t.name, songs: songs, err: err}
		}(t)
	}
	results := make([]taskResult, 0, len(tasks))
	var firstErr error
	for i := 0; i < len(tasks); i++ {
		tr := <-ch
		if tr.err != nil {
			if firstErr == nil {
				firstErr = tr.err
			}
			continue
		}
		results = append(results, tr)
	}
	// 主题标签流优先，发现流与兜底风格只用于补量。
	sort.SliceStable(results, func(i, j int) bool {
		return strings.HasPrefix(results[i].name, "primary") && !strings.HasPrefix(results[j].name, "primary")
	})
	out := make([]kgFeedCandidate, 0, 64)
	for _, tr := range results {
		for _, raw := range tr.songs {
			c, ok := raw.candidate()
			if !ok {
				continue
			}
			if _, dup := seen[c.Hash]; dup {
				continue
			}
			seen[c.Hash] = struct{}{}
			out = append(out, c)
		}
	}
	if len(out) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

// collectKugouFeedCandidates 并发拉一轮发现流 + 两个风格 tag，按来源优先级收拢候选。
func (s *service) collectKugouFeedCandidates(ctx context.Context, cookie string, round int, seen map[string]struct{}) ([]kgFeedCandidate, error) {
	moduleKey := kgFeedModules[round%len(kgFeedModules)]
	tagA := kgFeedStyleTags[(round*2)%len(kgFeedStyleTags)]
	tagB := kgFeedStyleTags[(round*2+1)%len(kgFeedStyleTags)]

	type fetchTask struct {
		name  string
		path  string
		extra map[string]string
		key   string
	}
	tasks := []fetchTask{
		{"discover:" + moduleKey, kgFeedDiscoverPath, map[string]string{"module_key": moduleKey}, "song_info_list"},
		{"style:" + tagA, kgFeedStylePath, map[string]string{"tagids": tagA}, "song_list"},
		{"style:" + tagB, kgFeedStylePath, map[string]string{"tagids": tagB}, "song_list"},
	}

	type taskResult struct {
		name  string
		songs []kgFeedRawSong
		err   error
	}
	rctx, cancel := context.WithTimeout(ctx, s.feedRoundTimeout())
	defer cancel()
	ch := make(chan taskResult, len(tasks))
	for _, t := range tasks {
		go func(t fetchTask) {
			songs, err := s.kugouFeedFetch(rctx, cookie, t.path, t.extra, t.key)
			ch <- taskResult{name: t.name, songs: songs, err: err}
		}(t)
	}

	results := make([]taskResult, 0, len(tasks))
	var firstErr error
	for i := 0; i < len(tasks); i++ {
		tr := <-ch
		if tr.err != nil {
			if firstErr == nil {
				firstErr = tr.err
			}
			continue
		}
		results = append(results, tr)
	}
	// 保持「发现流优先、风格流补量」的顺序。
	sort.SliceStable(results, func(i, j int) bool {
		return strings.HasPrefix(results[i].name, "discover") && !strings.HasPrefix(results[j].name, "discover")
	})

	out := make([]kgFeedCandidate, 0, 64)
	for _, tr := range results {
		for _, raw := range tr.songs {
			c, ok := raw.candidate()
			if !ok {
				continue
			}
			if _, dup := seen[c.Hash]; dup {
				continue
			}
			seen[c.Hash] = struct{}{}
			out = append(out, c)
		}
	}
	if len(out) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

func (s *service) feedRoundTimeout() time.Duration {
	return 12 * time.Second
}

// kugouFeedFetch 调一次签名网关推荐接口并解出指定列表字段。
func (s *service) kugouFeedFetch(ctx context.Context, cookie, path string, extra map[string]string, listKey string) ([]kgFeedRawSong, error) {
	params, err := kgFeedBaseParams(cookie)
	if err != nil {
		return nil, err
	}
	for k, v := range extra {
		params[k] = v
	}
	body := []byte("{}")
	rawURL := kgFeedGatewayBase + path + "?" + recognizeSignQuery(params, body)
	status, _, raw, err := s.doHTTP(ctx, http.MethodPost, rawURL, map[string]string{
		"User-Agent":   recognizeUserAgent,
		"Content-Type": "application/json; charset=utf-8",
	}, body)
	if err != nil {
		return nil, fmt.Errorf("酷狗推荐流请求失败：%s", err.Error())
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("酷狗推荐流请求失败（HTTP %d）", status)
	}
	root, ok := decodeJSONObject(raw)
	if !ok {
		return nil, fmt.Errorf("酷狗推荐流响应格式无效")
	}
	if ec, ok := jInt(root, "error_code"); ok && ec != 0 {
		return nil, fmt.Errorf("酷狗推荐流失败（code=%d）", ec)
	}
	if st, ok := jInt(root, "status"); ok && st == 0 {
		return nil, fmt.Errorf("酷狗推荐流失败（status=0）")
	}
	data := objAt(root, "data")
	if data == nil {
		return nil, fmt.Errorf("酷狗推荐流返回空数据")
	}
	rawList := arrAt(data, listKey)
	out := make([]kgFeedRawSong, 0, len(rawList))
	for _, item := range rawList {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		b, err := json.Marshal(m)
		if err != nil {
			continue
		}
		var song kgFeedRawSong
		if json.Unmarshal(b, &song) == nil {
			out = append(out, song)
		}
	}
	return out, nil
}

// kgFeedBaseParams 构造推荐网关的公共 query 参数（登录态可用时带 token，匿名也能取流）。
func kgFeedBaseParams(cookie string) (map[string]string, error) {
	userID, token := "0", ""
	if auth, err := kugouAuth(cookie); err == nil {
		if v := strings.TrimSpace(auth.UserID); v != "" {
			userID = v
		}
		token = strings.TrimSpace(auth.Token)
	}
	mid, dfid, uuid := recognizeDevice(cookie)
	params := map[string]string{
		"appid":      recognizeAppID,
		"clienttime": strconv.FormatInt(time.Now().Unix(), 10),
		"clientver":  recognizeClientVer,
		"dfid":       dfid,
		"mid":        mid,
		"uuid":       uuid,
		"userid":     userID,
	}
	if token != "" {
		params["token"] = token
	}
	return params, nil
}

// verifyKugouFeedPlayable 并发用 trackercdn 验证候选是否能拿到真实地址（status=1 + url）。
func (s *service) verifyKugouFeedPlayable(ctx context.Context, cands []kgFeedCandidate) []kgFeedCandidate {
	return s.verifyKugouFeedPlayableN(ctx, cands, kgFeedVerifyCap)
}

func (s *service) verifyKugouFeedPlayableN(ctx context.Context, cands []kgFeedCandidate, cap int) []kgFeedCandidate {
	n := len(cands)
	if n > cap {
		n = cap
	}
	ok := make([]bool, n)
	sem := make(chan struct{}, kgFeedVerifyWork)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			vctx, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			ok[i] = s.trackerCdnPlayable(vctx, cands[i].Hash)
		}(i)
	}
	wg.Wait()
	out := make([]kgFeedCandidate, 0, n)
	for i := 0; i < n; i++ {
		if ok[i] {
			out = append(out, cands[i])
		}
	}
	return out
}

// trackerCdnPlayable 查 trackercdn：key = md5(HASH + "kgcloudv2")，status=1 且有 url 才算可播。
func (s *service) trackerCdnPlayable(ctx context.Context, hash string) bool {
	hash = strings.ToUpper(strings.TrimSpace(hash))
	if hash == "" {
		return false
	}
	key := md5HexText(hash + "kgcloudv2")
	rawURL := kgTrackerCdnBase + "/i/v2/?key=" + key + "&hash=" + hash +
		"&br=hq&appid=1005&pid=2&cmd=25&behavior=play"
	status, _, raw, err := s.doHTTP(ctx, http.MethodGet, rawURL, map[string]string{"User-Agent": recognizeUserAgent}, nil)
	if err != nil || status < 200 || status >= 300 {
		return false
	}
	root, ok := decodeJSONObject(raw)
	if !ok {
		return false
	}
	if st, ok := jInt(root, "status"); !ok || st != 1 {
		return false
	}
	for _, iv := range arrAt(root, "url") {
		if u, ok := iv.(string); ok && strings.TrimSpace(u) != "" {
			return true
		}
	}
	return false
}

func kgFeedSongFromCandidate(c kgFeedCandidate) Song {
	song := Song{
		Title:        c.Title,
		Artist:       c.Artist,
		Album:        c.Album,
		AlbumID:      c.AlbumID,
		DurationMs:   c.DurationMS,
		Source:       "kugou",
		RemoteID:     c.Hash,
		ArtworkURL:   c.Cover,
		PlatformData: map[string]string{"hash": c.Hash},
	}
	if c.AlbumAudio != "" {
		song.PlatformData["album_audio_id"] = c.AlbumAudio
	}
	if c.AlbumID != "" {
		song.PlatformData["album_id"] = c.AlbumID
	}
	return song
}
