package qs

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---------------- JSON helpers (PHP loose typing) ----------------

func decodeJSON(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func asSlice(v any) []any {
	if s, ok := v.([]any); ok {
		return s
	}
	return nil
}

func jsonValueString(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case json.Number:
		return string(t)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		if t {
			return "1"
		}
		return ""
	default:
		b, err := marshalJSON(t)
		if err != nil {
			return ""
		}
		return string(b)
	}
}

func asInt(v any) int64 {
	switch t := v.(type) {
	case json.Number:
		if n, err := t.Int64(); err == nil {
			return n
		}
		if f, err := t.Float64(); err == nil {
			return int64(f)
		}
		return 0
	case float64:
		return int64(t)
	case int:
		return int64(t)
	case int64:
		return t
	case string:
		return int64(phpInt(t))
	case bool:
		if t {
			return 1
		}
		return 0
	}
	return 0
}

func asFloat(v any) float64 {
	switch t := v.(type) {
	case json.Number:
		if f, err := t.Float64(); err == nil {
			return f
		}
		return 0
	case float64:
		return t
	case int:
		return float64(t)
	case int64:
		return float64(t)
	case string:
		if f, err := strconv.ParseFloat(t, 64); err == nil {
			return f
		}
		return 0
	case bool:
		if t {
			return 1
		}
		return 0
	}
	return 0
}

// truthy mirrors PHP's !empty($v) semantics.
func truthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != "" && t != "0"
	case json.Number:
		f, err := t.Float64()
		return err == nil && f != 0
	case float64:
		return t != 0
	case []any:
		return len(t) > 0
	case map[string]any:
		return len(t) > 0
	}
	return true
}

func hasNonNull(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	v, ok := m[key]
	return ok && v != nil
}

// objectOf accepts JSON objects (and lists, like PHP is_array) but rejects
// scalars/null, matching `if (!is_array($j))`.
func objectOf(v any) (map[string]any, bool) {
	if m, ok := v.(map[string]any); ok {
		return m, true
	}
	if _, ok := v.([]any); ok {
		return map[string]any{}, true
	}
	return nil, false
}

// ---------------- business types ----------------

type trackItem struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Artist        string `json:"artist"`
	Album         string `json:"album"`
	DurationMs    int64  `json:"durationMs"`
	Cover         string `json:"cover"`
	VIP           bool   `json:"vip"`
	ClimaxStartMs int64  `json:"climaxStartMs,omitempty"`
	ClimaxEndMs   int64  `json:"climaxEndMs,omitempty"`
}

type feedResult struct {
	Tracks  []trackItem `json:"tracks"`
	HasMore bool        `json:"has_more"`
	// NextSession 是下一页该用的 session（上游一次只给 6 首，多批拼页后要告诉客户端接着从哪取）
	NextSession int `json:"next_session,omitempty"`
}

type lyricResult struct {
	Content                string `json:"content"`
	Type                   string `json:"type"`
	Contributor            string `json:"contributor"`
	TranslationContributor string `json:"translationContributor"`
	TranslationLrc         string `json:"translationLrc,omitempty"`
	RomanLrc               string `json:"romanLrc,omitempty"`
}

type streamMeta struct {
	quality          string
	codec            string
	trackDurationMs  int64
	streamDurationMs int64
	preview          bool
	path             string
	cached           bool
}

type videoModel struct {
	list            []any
	videoDuration   float64
	trackDurationMs int64
}

type feedPlayed struct {
	Type        string `json:"type"`
	Duration    int    `json:"duration"`
	MediaID     string `json:"media_id"`
	PlayedMills int    `json:"played_mills"`
}

type feedCounts struct {
	MixSessionCount int `json:"mix_session_count"`
}

type feedBody struct {
	IsFirstRequest    bool         `json:"is_first_request"`
	PlayedMedia       []feedPlayed `json:"played_media"`
	IsDidFirstRequest bool         `json:"is_did_first_request"`
	FeedCounts        feedCounts   `json:"feed_counts"`
	DidFirstUseTime   int64        `json:"did_first_use_time"`
}

type trackBody struct {
	TrackID   string `json:"track_id"`
	MediaType string `json:"media_type"`
	QueueType string `json:"queue_type"`
	SceneName string `json:"scene_name"`
}

// ---------------- search / feed / track ----------------

var (
	playedIDRe = regexp.MustCompile(`^\d{6,}$`)
	trackIDRe  = regexp.MustCompile(`^\d{10,}$`)
	expiryRe   = regexp.MustCompile(`^\d{10,}$`)
	digitsRe   = regexp.MustCompile(`\D+`)
)

// search mirrors QishuiApi::search: up to 3 pages, aggregated & de-duped by
// cursor, truncated to limit.
func (c *client) search(ctx context.Context, keyword string, limit int) ([]trackItem, error) {
	raw, err := c.searchRawTracks(ctx, keyword, limit)
	if err != nil {
		return nil, err
	}
	if len(raw) > limit {
		raw = raw[:limit]
	}
	tracks := make([]trackItem, 0, len(raw))
	for _, t := range raw {
		tracks = append(tracks, c.toTrack(t))
	}
	return tracks, nil
}

// searchRawTracks returns raw track objects from up to 3 search pages. want > 0
// stops early once enough unique tracks have been collected.
func (c *client) searchRawTracks(ctx context.Context, keyword string, want int) ([]map[string]any, error) {
	tracks := make([]map[string]any, 0, 16)
	seen := map[string]bool{}
	cursor := "0"
	for page := 0; page < 3 && (want <= 0 || len(tracks) < want); page++ {
		params := withParams(c.pcParams(),
			qsParam{"q", keyword},
			qsParam{"cursor", cursor},
			qsParam{"search_id", uuidV4()},
			qsParam{"search_method", "input"},
			qsParam{"debug_params", ""},
			qsParam{"from_search_id", ""},
			qsParam{"search_scene", ""},
			qsParam{"_rticket", strconv.FormatInt(time.Now().UnixMilli(), 10)},
		)
		url := c.apiBase + "/luna/pc/search/track?" + buildQuery(params)
		headers := c.baseHeaders(c.readCookieFor(ctx))
		headers = headers.set("x-luna-is-local-user", "0")

		body, err := c.signedGet(ctx, url, headers)
		if err != nil {
			return nil, err
		}
		if body == "" {
			return nil, errors.New("search: empty body (sign rejected)")
		}
		raw, err := decodeJSON([]byte(body))
		if err != nil {
			return nil, errors.New("search: invalid json")
		}
		j, ok := objectOf(raw)
		if !ok {
			return nil, errors.New("search: invalid json")
		}

		next := ""
		hasNext := false
		got := false
		for _, g := range asSlice(j["result_groups"]) {
			group := asMap(g)
			if group == nil {
				continue
			}
			if !hasNext && truthy(group["has_more"]) {
				if nc, exists := group["next_cursor"]; exists && nc != nil && jsonValueString(nc) != "" {
					next = jsonValueString(nc)
					hasNext = true
				}
			}
			for _, it := range asSlice(group["data"]) {
				t, ok := entityTrack(asMap(asMap(it)["entity"])["track"])
				if !ok {
					continue
				}
				id := jsonValueString(t["id"])
				if id != "" && seen[id] {
					continue
				}
				if id != "" {
					seen[id] = true
				}
				tracks = append(tracks, t)
				got = true
			}
		}
		if !hasNext || !got {
			break
		}
		cursor = next
	}
	return tracks, nil
}

// entityTrack applies PHP's `$t && isset($t['id']) && media_type === 'track'`.
func entityTrack(v any) (map[string]any, bool) {
	t := asMap(v)
	if t == nil {
		return nil, false
	}
	if !hasNonNull(t, "id") {
		return nil, false
	}
	mediaType := "track"
	if mv, ok := t["media_type"]; ok && mv != nil {
		s, isStr := mv.(string)
		if !isStr {
			return nil, false
		}
		mediaType = s
	}
	if mediaType != "track" {
		return nil, false
	}
	return t, true
}

func (c *client) toTrack(t map[string]any) trackItem {
	album := ""
	if a := asMap(t["album"]); a != nil {
		album = jsonValueString(a["name"])
	}
	item := trackItem{
		ID:         jsonValueString(t["id"]),
		Name:       jsonValueString(t["name"]),
		Artist:     artistNames(t["artists"]),
		Album:      album,
		DurationMs: asInt(t["duration"]),
		Cover:      pickCover(t),
		VIP:        isVipTrack(t),
	}
	// Qishui track objects carry a chorus object; start is milliseconds, while
	// duration is usually 0 (not populated upstream) so end stays optional.
	if chorus := asMap(t["chorus"]); chorus != nil {
		start := asInt(chorus["start"])
		if start > 0 {
			item.ClimaxStartMs = start
			if d := asInt(chorus["duration"]); d > 0 {
				end := start + d
				if item.DurationMs > 0 && end > item.DurationMs {
					end = item.DurationMs
				}
				if end > start {
					item.ClimaxEndMs = end
				}
			}
		}
	}
	return item
}

func artistNames(v any) string {
	names := make([]string, 0, 4)
	for _, a := range asSlice(v) {
		am := asMap(a)
		if am == nil {
			continue
		}
		if nv, ok := am["name"]; ok {
			names = append(names, jsonValueString(nv))
		}
	}
	return strings.Join(names, "/")
}

func isVipTrack(t map[string]any) bool {
	li := asMap(t["label_info"])
	if li == nil {
		return false
	}
	for _, k := range []string{
		"only_vip_playable", "only_vip_download",
		"quality_only_vip_can_play", "quality_only_vip_can_download",
	} {
		if truthy(li[k]) {
			return true
		}
	}
	return false
}

// buildImageURL mirrors QishuiApi::buildImageUrl (URLInfo → full cover URL).
func buildImageURL(u any, size int) (string, bool) {
	um := asMap(u)
	if um == nil {
		return "", false
	}
	uri := jsonValueString(um["uri"])
	if uri == "" {
		return "", false
	}
	urls := asSlice(um["urls"])
	if len(urls) == 0 {
		return "", false
	}
	tpl := ""
	if tp := jsonValueString(um["template_prefix"]); tp != "" {
		tpl = tp + "-crop-center:" + strconv.Itoa(size) + ":" + strconv.Itoa(size) + ".jpg"
	} else {
		tpl = "c5_" + strconv.Itoa(size) + "x" + strconv.Itoa(size) + ".jpg"
	}
	return jsonValueString(urls[0]) + uri + "~" + tpl, true
}

func nested(v any, keys ...string) any {
	cur := v
	for _, k := range keys {
		m := asMap(cur)
		if m == nil {
			return nil
		}
		cur = m[k]
	}
	return cur
}

func urlListFirst(v any) string {
	m := asMap(v)
	if m == nil {
		return ""
	}
	list := asSlice(m["url_list"])
	if len(list) == 0 {
		return ""
	}
	return jsonValueString(list[0])
}

var (
	qsCropSizeRe = regexp.MustCompile(`-crop-center:\d+:\d+`)
	qsC5SizeRe   = regexp.MustCompile(`c5_\d+x\d+`)
)

func upgradeQSImage(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	raw = strings.ReplaceAll(raw, "http://", "https://")
	raw = qsCropSizeRe.ReplaceAllString(raw, "-crop-center:1440:1440")
	raw = qsC5SizeRe.ReplaceAllString(raw, "c5_1440x1440")
	return raw
}

// pickCover mirrors QishuiApi::pickCover.
func pickCover(t map[string]any) string {
	for _, candidate := range []any{
		nested(t, "album", "url_cover"),
		t["url_cover"],
		t["cover"],
	} {
		if built, ok := buildImageURL(candidate, 1440); ok {
			return upgradeQSImage(built)
		}
	}
	for _, candidate := range []string{
		urlListFirst(nested(t, "album", "cover")),
		jsonValueString(nested(t, "album", "cover_url")),
		urlListFirst(t["cover"]),
		jsonValueString(t["cover_url"]),
		urlListFirst(t["cover_large"]),
	} {
		if candidate != "" {
			return upgradeQSImage(candidate)
		}
	}
	return ""
}

// feed mirrors QishuiApi::feed (song-tab recommendation stream).
func (c *client) feed(ctx context.Context, playedIDs []string, session int) (feedResult, error) {
	if session < 1 {
		session = 1
	}
	played := make([]feedPlayed, 0, len(playedIDs))
	for _, id := range playedIDs {
		if !playedIDRe.MatchString(id) {
			continue
		}
		played = append(played, feedPlayed{Type: "track", Duration: 0, MediaID: id, PlayedMills: 1500})
	}
	params := c.pcParams()
	url := c.apiBase + "/luna/pc/feed/song-tab?" + buildQuery(params)
	headers := c.baseHeaders(c.readCookie())
	headers = headers.set("x-luna-is-local-user", "0")

	bodyJSON, err := marshalJSON(feedBody{
		IsFirstRequest:    len(played) == 0,
		PlayedMedia:       played,
		IsDidFirstRequest: true,
		FeedCounts:        feedCounts{MixSessionCount: session},
		DidFirstUseTime:   1796054589,
	})
	if err != nil {
		return feedResult{}, err
	}
	body, err := c.signedPost(ctx, url, headers, bodyJSON)
	if err != nil {
		return feedResult{}, err
	}
	if body == "" {
		return feedResult{}, errors.New("feed: empty body (sign rejected)")
	}
	raw, err := decodeJSON([]byte(body))
	if err != nil {
		return feedResult{}, errors.New("feed: invalid json")
	}
	j, ok := objectOf(raw)
	if !ok {
		return feedResult{}, errors.New("feed: invalid json")
	}
	tracks := make([]trackItem, 0, 8)
	for _, it := range asSlice(j["items"]) {
		t, ok := entityTrack(nested(it, "entity", "track_wrapper", "track"))
		if !ok {
			continue
		}
		tracks = append(tracks, c.toTrack(t))
	}
	return feedResult{Tracks: tracks, HasMore: truthy(j["has_more"])}, nil
}

// getTrack mirrors QishuiApi::getTrack (track_v2 metadata + video_model).
func (c *client) getTrack(ctx context.Context, trackID string) (map[string]any, error) {
	params := c.pcParams()
	url := c.apiBase + "/luna/pc/track_v2?" + buildQuery(params)
	bodyJSON, err := marshalJSON(trackBody{
		TrackID:   trackID,
		MediaType: "track",
		QueueType: "favorite_track_playlist",
		SceneName: "library",
	})
	if err != nil {
		return nil, err
	}
	body, err := c.signedPost(ctx, url, c.baseHeaders(c.readCookieFor(ctx)), bodyJSON)
	if err != nil {
		return nil, err
	}
	if body == "" {
		return nil, errors.New("track_v2: empty body (sign rejected or no entitlement)")
	}
	raw, err := decodeJSON([]byte(body))
	if err != nil {
		return nil, errors.New("track_v2: invalid json")
	}
	j, ok := objectOf(raw)
	if !ok {
		return nil, errors.New("track_v2: invalid json")
	}
	return j, nil
}

// ---------------- lyric ----------------

func (c *client) lyric(ctx context.Context, trackID string) (lyricResult, error) {
	j, err := c.getTrack(ctx, trackID)
	if err != nil {
		return lyricResult{}, err
	}
	ly := asMap(j["lyric"])
	if ly == nil {
		return lyricResult{}, errors.New("no lyric")
	}
	contentVal, exists := ly["content"]
	if !exists || contentVal == nil {
		return lyricResult{}, errors.New("no lyric")
	}
	content := jsonValueString(contentVal)
	if content == "" {
		return lyricResult{}, errors.New("no lyric")
	}
	typ := jsonValueString(ly["type"])
	if typ == "krc" {
		content = krcToLrc(content)
	}
	translationLrc, romanLrc := parseQishuiTranslations(jsonValueString(ly["translations"]))
	return lyricResult{
		Content:                content,
		Type:                   typ,
		Contributor:            jsonValueString(nested(ly, "lyric_contributor", "user", "nickname")),
		TranslationContributor: jsonValueString(nested(ly, "translation_contributor", "user", "nickname")),
		TranslationLrc:         translationLrc,
		RomanLrc:               romanLrc,
	}, nil
}

// parseQishuiTranslations 从 track_v2.lyric.translations 里取翻译和罗马音。
//
// 上游字段是一个 JSON 字符串，形如 {"cn":"[00:01.60]如果...\n..."}；
// 以前后端只回 content，把这份现成的外语翻译直接丢了。
// 中文翻译优先取 cn/zh；罗马音兼容 roma/roman/romaji/pinyin 等键。
func parseQishuiTranslations(raw string) (translationLrc, romanLrc string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ""
	}
	// 兼容偶发的双重 JSON 编码：translations 本身是被引号包起来的字符串。
	if strings.HasPrefix(raw, "\"") {
		var inner string
		if err := json.Unmarshal([]byte(raw), &inner); err == nil && strings.TrimSpace(inner) != "" {
			raw = strings.TrimSpace(inner)
		}
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err != nil || len(obj) == 0 {
		// 不是语言键对象时，按普通 LRC 翻译处理。
		if strings.HasPrefix(raw, "[") {
			return raw, ""
		}
		return "", ""
	}
	norm := make(map[string]string, len(obj))
	for k, v := range obj {
		if s := strings.TrimSpace(jsonValueString(v)); s != "" {
			norm[strings.ToLower(strings.TrimSpace(k))] = s
		}
	}
	pick := func(keys ...string) string {
		for _, k := range keys {
			if v := norm[k]; v != "" {
				return v
			}
		}
		return ""
	}
	translationLrc = pick("cn", "zh", "zh-cn", "zh_cn", "zh-hans", "zh-hant", "chs", "cht")
	romanLrc = pick("roma", "roman", "romaji", "romanization", "pinyin")
	if translationLrc == "" && romanLrc == "" && len(norm) > 0 {
		// 没有中文时取语言键排序后的第一条翻译，保证其他语种用户也能拿到翻译。
		keys := make([]string, 0, len(norm))
		for k := range norm {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		translationLrc = norm[keys[0]]
	}
	return translationLrc, romanLrc
}

var (
	krcLineRe  = regexp.MustCompile(`^\[(\d+),(\d+)\](.*)$`)
	krcTokenRe = regexp.MustCompile(`<(\d+),\d+(?:,\d+)?>|[^<]+`)
)

// krcToLrc mirrors QishuiApi::krcToLrc: KRC word timing → per-character LRC.
func krcToLrc(krc string) string {
	out := make([]string, 0, 64)
	for _, raw := range strings.Split(strings.ReplaceAll(krc, "\r\n", "\n"), "\n") {
		line := trimPHPSpace(raw)
		if line == "" {
			continue
		}
		m := krcLineRe.FindStringSubmatch(line)
		if m == nil {
			out = append(out, line)
			continue
		}
		lineStart := phpInt(m[1])
		rest := m[3]
		tokens := krcTokenRe.FindAllString(rest, -1)
		if len(tokens) == 0 {
			out = append(out, rest)
			continue
		}
		pending := lineStart
		var tags strings.Builder
		for _, tok := range tokens {
			if tok[0] == '<' {
				comma := strings.IndexByte(tok, ',')
				offset := 0
				if comma > 1 {
					offset = phpInt(tok[1:comma])
				}
				pending = lineStart + offset
				continue
			}
			for _, ch := range tok {
				tags.WriteString(wordTag(pending))
				tags.WriteRune(ch)
			}
		}
		if tags.Len() > 0 {
			out = append(out, tags.String())
		}
	}
	return strings.Join(out, "\n")
}

func wordTag(ms int) string {
	if ms < 0 {
		ms = 0
	}
	return fmt.Sprintf("[%02d:%02d.%03d]", ms/60000, (ms%60000)/1000, ms%1000)
}

// ---------------- video model / quality selection ----------------

// videoModelFor fetches track_v2 and resolves its (possibly triple-encoded)
// video_model.
func (c *client) videoModelFor(ctx context.Context, trackID string) (videoModel, error) {
	j, err := c.getTrack(ctx, trackID)
	if err != nil {
		return videoModel{}, err
	}
	return resolveVideoModel(j)
}

func resolveVideoModel(j map[string]any) (videoModel, error) {
	track := asMap(j["track"])
	if !hasNonNull(track, "id") {
		track = asMap(j["track_info"])
	}
	var fullMs int64
	if track != nil {
		fullMs = asInt(track["duration"])
	}

	var vm any
	if tp := asMap(j["track_player"]); tp != nil {
		vm = tp["video_model"]
	}
	var text any
	if s, ok := vm.(string); ok {
		text = s
	} else if b, err := marshalJSON(vm); err == nil {
		text = string(b)
	} else {
		text = "null"
	}
	for i := 0; i < 3; i++ {
		s, ok := text.(string)
		if !ok || s == "" || s[0] != '"' {
			break
		}
		var out string
		if err := json.Unmarshal([]byte(s), &out); err != nil {
			text = nil
			break
		}
		text = out
	}

	var data map[string]any
	if s, ok := text.(string); ok {
		if v, err := decodeJSON([]byte(s)); err == nil {
			data = asMap(v)
		}
	} else {
		data = asMap(text)
	}
	var list []any
	if data != nil {
		list = asSlice(data["video_list"])
	}
	if len(list) == 0 {
		return videoModel{}, errors.New("no video_list")
	}
	return videoModel{
		list:            list,
		videoDuration:   asFloat(data["video_duration"]),
		trackDurationMs: fullMs,
	}, nil
}

func entryQuality(entry map[string]any) string {
	if vm := asMap(entry["video_meta"]); vm != nil {
		return jsonValueString(vm["quality"])
	}
	return ""
}

func entryCodec(entry map[string]any) string {
	if vm := asMap(entry["video_meta"]); vm != nil {
		return jsonValueString(vm["codec_type"])
	}
	return ""
}

// pickEntry mirrors QishuiApi::pickEntry: exact quality, else rank fallback.
func pickEntry(list []any, quality string) (map[string]any, error) {
	wanted := strings.ToLower(strings.TrimSpace(quality))
	if wanted != "" && wanted != "auto" {
		if alias, ok := qualityAlias[wanted]; ok {
			wanted = alias
		}
		for _, v := range list {
			entry := asMap(v)
			if entry == nil {
				continue
			}
			if entryQuality(entry) == wanted {
				return entry, nil
			}
		}
	}
	entries := make([]map[string]any, 0, len(list))
	for _, v := range list {
		if entry := asMap(v); entry != nil {
			entries = append(entries, entry)
		}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		return qualityRank[entryQuality(entries[i])] > qualityRank[entryQuality(entries[j])]
	})
	for _, entry := range entries {
		if jsonValueString(entry["main_url"]) != "" {
			return entry, nil
		}
	}
	return nil, errors.New("no stream")
}

// entryMeta mirrors QishuiApi::entryMeta.
func entryMeta(entry map[string]any, model videoModel) streamMeta {
	return streamMeta{
		quality:          entryQuality(entry),
		codec:            entryCodec(entry),
		trackDurationMs:  model.trackDurationMs,
		streamDurationMs: int64(math.Round(model.videoDuration * 1000)),
		preview: model.trackDurationMs > 0 && model.videoDuration > 0 &&
			model.videoDuration*1000+5000 < float64(model.trackDurationMs),
	}
}

// encryptAuth mirrors `spade_a ?? play_auth` (null coalescing, then !$auth).
func encryptAuth(entry map[string]any) string {
	ci := asMap(entry["encrypt_info"])
	if ci == nil {
		return ""
	}
	if v, ok := ci["spade_a"]; ok && v != nil {
		return jsonValueString(v)
	}
	if v, ok := ci["play_auth"]; ok && v != nil {
		return jsonValueString(v)
	}
	return ""
}

// ---------------- stream url signing ----------------

func (c *client) streamTokenOn() bool { return c.streamToken != "" }

// streamSignature mirrors QishuiApi::streamSignature: first 32 hex chars.
func (c *client) streamSignature(trackID, q, e string) string {
	mac := hmac.New(sha256.New, []byte(c.streamToken))
	mac.Write([]byte(trackID + "|" + q + "|" + e))
	sum := hex.EncodeToString(mac.Sum(nil))
	if len(sum) > 32 {
		sum = sum[:32]
	}
	return sum
}

// checkStreamAuth mirrors QishuiApi::checkStreamAuth.
func (c *client) checkStreamAuth(trackID, q, e, s string) bool {
	if c.streamToken == "" {
		return true
	}
	if !expiryRe.MatchString(e) {
		return false
	}
	expires, err := strconv.ParseInt(e, 10, 64)
	if err != nil || expires < time.Now().Unix() {
		return false
	}
	want := c.streamSignature(trackID, q, e)
	return subtle.ConstantTimeCompare([]byte(want), []byte(s)) == 1
}

// streamURLFor mirrors QishuiApi::streamUrlFor.
func (c *client) streamURLFor(ctx context.Context, trackID, quality, selfBase string) (string, streamMeta, error) {
	model, err := c.videoModelFor(ctx, trackID)
	if err != nil {
		return "", streamMeta{}, err
	}
	entry, err := pickEntry(model.list, quality)
	if err != nil {
		return "", streamMeta{}, err
	}
	meta := entryMeta(entry, model)
	query := []qsParam{{"id", trackID}, {"q", meta.quality}}
	if c.streamTokenOn() {
		e := strconv.FormatInt(time.Now().Unix()+qsURLTTL, 10)
		query = append(query, qsParam{"e", e}, qsParam{"s", c.streamSignature(trackID, meta.quality, e)})
	}
	url := strings.TrimRight(selfBase, "/") + "/api/stream?" + buildQuery(query)
	return url, meta, nil
}

// ---------------- decrypt cache ----------------

// ensureDecoded mirrors QishuiApi::ensureDecoded: same cache key
// (digits-only id + "_" + quality + ".m4a"), single-flight per file instead of
// flock, atomic tmp+rename write.
func (c *client) ensureDecoded(ctx context.Context, trackID, quality string) (streamMeta, error) {
	model, err := c.videoModelFor(ctx, trackID)
	if err != nil {
		return streamMeta{}, err
	}
	entry, err := pickEntry(model.list, quality)
	if err != nil {
		return streamMeta{}, err
	}
	meta := entryMeta(entry, model)
	q := meta.quality

	// PHP uses @mkdir(..., 0775, true); failures are ignored.
	_ = os.MkdirAll(c.cacheDir, 0o775)

	final := filepath.Join(c.cacheDir, digitsRe.ReplaceAllString(trackID, "")+"_"+q+".m4a")
	meta.path = final
	if fi, statErr := os.Stat(final); statErr == nil && !fi.IsDir() {
		meta.cached = true
		return meta, nil
	}

	auth := encryptAuth(entry)
	if auth == "" {
		return streamMeta{}, errors.New("no spade_a")
	}
	mainURL := jsonValueString(entry["main_url"])

	v, err, _ := c.sf.Do(final, func() (any, error) {
		return c.decodeAndCache(ctx, final, mainURL, auth, meta)
	})
	if err != nil {
		return streamMeta{}, err
	}
	out, _ := v.(streamMeta)
	return out, nil
}

func (c *client) decodeAndCache(ctx context.Context, final, mainURL, auth string, meta streamMeta) (streamMeta, error) {
	if fi, err := os.Stat(final); err == nil && !fi.IsDir() {
		meta.cached = true
		return meta, nil
	}
	if mainURL == "" {
		return streamMeta{}, errors.New("no stream")
	}

	dlCtx, cancel := context.WithTimeout(ctx, 300*time.Second)
	defer cancel()
	select {
	case decodeSlots <- struct{}{}:
		defer func() { <-decodeSlots }()
	case <-dlCtx.Done():
		return streamMeta{}, dlCtx.Err()
	}
	req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, mainURL, nil)
	if err != nil {
		return streamMeta{}, fmt.Errorf("stream http %d", 0)
	}
	resp, err := c.raw.Do(req)
	if err != nil {
		return streamMeta{}, fmt.Errorf("stream http %d", 0)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return streamMeta{}, fmt.Errorf("stream http %d", resp.StatusCode)
	}
	maxBytes := c.maxAudioBytes
	if maxBytes <= 0 {
		maxBytes = 64 << 20
	}
	if resp.ContentLength > maxBytes {
		return streamMeta{}, fmt.Errorf("stream exceeds configured limit (%d bytes)", maxBytes)
	}
	enc, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return streamMeta{}, fmt.Errorf("stream http %d", 0)
	}
	if int64(len(enc)) > maxBytes {
		return streamMeta{}, fmt.Errorf("stream exceeds configured limit (%d bytes)", maxBytes)
	}

	audio, err := qcDecryptAudio(enc, auth)
	if err == nil && int64(len(audio)) > maxBytes {
		return streamMeta{}, fmt.Errorf("decoded stream exceeds configured limit (%d bytes)", maxBytes)
	}
	if err != nil {
		return streamMeta{}, err
	}

	tmp := fmt.Sprintf("%s.%d.tmp", final, os.Getpid())
	if err := os.WriteFile(tmp, audio, 0o644); err != nil {
		_ = os.Remove(tmp)
		return streamMeta{}, errors.New("cache write failed")
	}
	if err := os.Rename(tmp, final); err != nil {
		_ = os.Remove(tmp)
		return streamMeta{}, errors.New("cache rename failed")
	}
	meta.cached = true
	return meta, nil
}
