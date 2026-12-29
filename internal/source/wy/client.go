package wy

import (
	"bytes"
	"context"
	crand "crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"ammusic/internal/deps"
	"ammusic/internal/upstream"
)

const (
	neUA    = "Mozilla/5.0 (Windows NT 10.0; WOW64) AppleWebKit/537.36 (KHTML, like Gecko) Safari/537.36 Chrome/91.0.4472.164 NeteaseMusicDesktop/2.10.2.200154"
	neWebUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/120.0 Safari/537.36"
	neBase  = "https://music.163.com"
	neIfc   = "https://interface3.music.163.com"
	neRefer = "https://music.163.com/"
)

// ---------------------------------------------------------------------------
// Cookie jar with PHP array_merge ordering: base defaults first, later values
// override in place, new keys append.
// ---------------------------------------------------------------------------

type cookieJar struct {
	order []string
	vals  map[string]string
}

func baseJar() *cookieJar {
	j := &cookieJar{vals: map[string]string{}}
	j.set("os", "pc")
	j.set("appver", "")
	j.set("osver", "")
	j.set("deviceId", "pyncm!")
	return j
}

func (j *cookieJar) clone() *cookieJar {
	c := &cookieJar{order: append([]string(nil), j.order...), vals: make(map[string]string, len(j.vals))}
	for k, v := range j.vals {
		c.vals[k] = v
	}
	return c
}

func (j *cookieJar) set(k, v string) {
	if _, ok := j.vals[k]; !ok {
		j.order = append(j.order, k)
	}
	j.vals[k] = v
}

// mergeRaw parses "k=v; k2=v2" like index.php (strpos('=') > 0).
func (j *cookieJar) mergeRaw(raw string) *cookieJar {
	c := j.clone()
	for _, pair := range strings.Split(raw, ";") {
		eq := strings.IndexByte(pair, '=')
		if eq <= 0 {
			continue
		}
		c.set(strings.TrimSpace(pair[:eq]), strings.TrimSpace(pair[eq+1:]))
	}
	return c
}

func (j *cookieJar) header() string {
	parts := make([]string, 0, len(j.order))
	for _, k := range j.order {
		parts = append(parts, k+"="+j.vals[k])
	}
	return strings.Join(parts, "; ")
}

func (j *cookieJar) has(k string) bool {
	v, ok := j.vals[k]
	return ok && strings.TrimSpace(v) != ""
}

func newJar(raw string) *cookieJar { return baseJar().mergeRaw(raw) }

// ---------------------------------------------------------------------------
// Upstream JSON value helpers (json.Number keeps 64-bit ids intact)
// ---------------------------------------------------------------------------

func decodeJSONObject(b []byte) (map[string]any, bool) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v map[string]any
	if err := dec.Decode(&v); err != nil || v == nil {
		return nil, false
	}
	return v, true
}

func mget(m map[string]any, k string) map[string]any {
	if m == nil {
		return nil
	}
	if v, ok := m[k].(map[string]any); ok {
		return v
	}
	return nil
}

func lget(m map[string]any, k string) []any {
	if m == nil {
		return nil
	}
	if v, ok := m[k].([]any); ok {
		return v
	}
	return nil
}

func strVal(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		if x {
			return "1"
		}
		return ""
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	default:
		return ""
	}
}

func sget(m map[string]any, k string) string {
	if m == nil {
		return ""
	}
	return strVal(m[k])
}

func intVal(v any) int64 {
	switch x := v.(type) {
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n
		}
		if f, err := x.Float64(); err == nil {
			return int64(f)
		}
	case string:
		return phpAtoi(x)
	case float64:
		return int64(x)
	case bool:
		if x {
			return 1
		}
	}
	return 0
}

func iget(m map[string]any, k string) int64 {
	if m == nil {
		return 0
	}
	return intVal(m[k])
}

func phpBool(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case json.Number:
		f, err := x.Float64()
		return err == nil && f != 0
	case string:
		return x != "" && x != "0"
	case float64:
		return x != 0
	}
	return false
}

// phpAtoi mirrors (int)"..." casting: leading whitespace, optional sign and
// numeric prefix; non-numeric yields 0.
func phpAtoi(s string) int64 {
	s = strings.TrimLeft(s, " \t\n\r\v")
	end := 0
	if end < len(s) && (s[end] == '+' || s[end] == '-') {
		end++
	}
	start := end
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	if end == start {
		return 0
	}
	n, err := strconv.ParseInt(s[:end], 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func phpTrim(s string) string { return strings.TrimSpace(s) }

func forceHTTPS(u string) string { return strings.ReplaceAll(u, "http://", "https://") }

// wyHDImage returns a high-resolution artwork URL for NetEase CDN images.
// Existing size parameters are replaced so cached low-resolution URLs cannot
// leak back through API responses.
func wyHDImage(raw string) string { return wyResize(raw, "1500y1500") }

func phpEmpty(s string) bool { return s == "" || s == "0" }

// ---------------------------------------------------------------------------
// API client (port of NeteaseMusicAPI)
// ---------------------------------------------------------------------------

type client struct {
	ctx context.Context
	d   *deps.Deps
	jar *cookieJar
}

func newClient(ctx context.Context, d *deps.Deps, rawCookie string) *client {
	return &client{ctx: ctx, d: d, jar: newJar(rawCookie)}
}

func (c *client) postForm(target, form string, referer string, timeout time.Duration) ([]byte, error) {
	headers := map[string]string{
		"User-Agent":   neUA,
		"Content-Type": "application/x-www-form-urlencoded",
		"Cookie":       c.jar.header(),
	}
	if referer != "" {
		headers["Referer"] = referer
	} else {
		headers["Referer"] = ""
	}
	resp, err := c.d.Up.DoRetry(c.ctx, upstream.Request{
		Method:  http.MethodPost,
		URL:     target,
		Body:    []byte(form),
		Headers: headers,
		Timeout: timeout,
	})
	if err != nil {
		return nil, fmt.Errorf("HTTP请求失败: 0 (%v)", err)
	}
	if resp.Status != http.StatusOK {
		return nil, fmt.Errorf("HTTP请求失败: %d", resp.Status)
	}
	return resp.Body, nil
}

// post is the encrypted POST used by eapi/weapi (empty Referer like PHP).
func (c *client) post(target, form string) ([]byte, error) {
	return c.postForm(target, form, "", 30*time.Second)
}

// simplePost keeps the PHP behaviour of not checking the HTTP status.
func (c *client) simplePost(target, form string) ([]byte, error) {
	resp, err := c.d.Up.DoRetry(c.ctx, upstream.Request{
		Method: http.MethodPost,
		URL:    target,
		Body:   []byte(form),
		Headers: map[string]string{
			"User-Agent":   neUA,
			"Content-Type": "application/x-www-form-urlencoded",
			"Referer":      neRefer,
			"Cookie":       c.jar.header(),
		},
		Timeout: 30 * time.Second,
	})
	if err != nil {
		return nil, fmt.Errorf("HTTP请求失败: 0 (%v)", err)
	}
	return resp.Body, nil
}

func (c *client) simpleGet(target string) ([]byte, error) {
	resp, err := c.d.Up.DoRetry(c.ctx, upstream.Request{
		Method: http.MethodGet,
		URL:    target,
		Headers: map[string]string{
			"User-Agent": neUA,
			"Referer":    neRefer,
			"Cookie":     c.jar.header(),
		},
		Timeout: 30 * time.Second,
	})
	if err != nil {
		return nil, fmt.Errorf("HTTP GET请求失败: 0")
	}
	if resp.Status != http.StatusOK {
		return nil, fmt.Errorf("HTTP GET请求失败: %d", resp.Status)
	}
	return resp.Body, nil
}

// headerConfig is the per-request "header" JSON shared by all eapi songs.
func headerConfig() string {
	h := obj().add("os", "pc").add("appver", "").add("osver", "").add("deviceId", "pyncm!").
		add("requestId", strconv.Itoa(randRequestID()))
	s, _ := encodePHP(h, true, true)
	return s
}

func randRequestID() int {
	b := make([]byte, 4)
	if _, err := crand.Read(b); err == nil {
		n := (uint64(b[0])<<24 | uint64(b[1])<<16 | uint64(b[2])<<8 | uint64(b[3])) % 10000001
		return 20000000 + int(n)
	}
	return 20000000
}

// eapiCall encrypts payload for path, POSTs to url and decodes the response.
func (c *client) eapiCall(path string, payload *pjObj) (map[string]any, error) {
	enc, err := eapiParams(path, payload)
	if err != nil {
		return nil, err
	}
	body, err := c.post(neIfc+path, "params="+url.QueryEscape(enc))
	if err != nil {
		return nil, err
	}
	j, _ := decodeJSONObject(body)
	return j, nil
}

// musicURL returns the raw getMusicUrl response (nil when not decodable).
func (c *client) musicURL(id, level string) (map[string]any, error) {
	payload := obj().
		add("ids", pjArr{id}).
		add("level", level).
		add("encodeType", "flac").
		add("header", headerConfig())
	if level == "sky" {
		payload.add("immerseType", "c51")
	}
	return c.eapiCall("/eapi/song/enhance/player/url/v1", payload)
}

// firstURL mirrors index.php::firstUrl.
func firstURL(raw map[string]any) string {
	for _, it := range lget(raw, "data") {
		item, ok := it.(map[string]any)
		if !ok {
			continue
		}
		u := sget(item, "url")
		if u != "" {
			return forceHTTPS(u)
		}
	}
	return ""
}

// firstURLAndBR returns the first playable URL plus its bitrate.
func firstURLAndBR(raw map[string]any) (string, int64) {
	for _, it := range lget(raw, "data") {
		item, ok := it.(map[string]any)
		if !ok {
			continue
		}
		if sget(item, "url") != "" {
			return forceHTTPS(sget(item, "url")), iget(item, "br")
		}
	}
	return "", 0
}

func (c *client) songURL(id, level string) (string, error) {
	raw, err := c.musicURL(id, level)
	if err != nil {
		return "", err
	}
	return firstURL(raw), nil
}

type searchSong struct {
	id       string
	name     string
	artists  string
	album    string
	picURL   string
	duration int64
}

func (c *client) search(keyword string, limit, offset int) ([]searchSong, int64, error) {
	payload := obj().
		add("s", keyword).
		add("type", 1).
		add("limit", limit).
		add("offset", offset).
		add("header", headerConfig())
	res, err := c.eapiCall("/eapi/cloudsearch/pc", payload)
	if err != nil {
		return nil, 0, err
	}
	songs := []searchSong{}
	total := int64(0)
	if result := mget(res, "result"); result != nil {
		total = iget(result, "songCount")
		for _, it := range lget(result, "songs") {
			item, ok := it.(map[string]any)
			if !ok {
				continue
			}
			names := make([]string, 0, 2)
			for _, a := range lget(item, "ar") {
				am, ok := a.(map[string]any)
				if !ok {
					continue
				}
				names = append(names, sget(am, "name"))
			}
			al := mget(item, "al")
			songs = append(songs, searchSong{
				id:       sget(item, "id"),
				name:     sget(item, "name"),
				artists:  strings.Join(names, "/"),
				album:    sget(al, "name"),
				picURL:   sget(al, "picUrl"),
				duration: iget(item, "dt"),
			})
		}
	}
	return songs, total, nil
}

func (c *client) lyric(id string) (string, error) {
	payload := obj().
		add("id", id).
		add("cp", "false").
		add("tv", "0").
		add("lv", "0").
		add("rv", "0").
		add("kv", "0").
		add("yv", "0").
		add("ytv", "0").
		add("yrv", "0").
		add("header", headerConfig())
	res, err := c.eapiCall("/eapi/song/lyric", payload)
	if err != nil {
		return "", err
	}
	return sget(mget(res, "lrc"), "lyric"), nil
}

func (c *client) songDetail(id string) (map[string]any, error) {
	cPayload, _ := encodePHP(pjArr{obj().add("id", phpAtoi(id)).add("v", 0)}, false, true)
	payload := obj().
		add("c", cPayload).
		add("header", headerConfig())
	return c.eapiCall("/eapi/v3/song/detail", payload)
}

type userPlaylist struct {
	id          string
	name        string
	cover       string
	trackCount  int64
	playCount   int64
	creator     string
	description string
	isLike      bool
	link        string
}

func (c *client) userPlaylists(uid string, limit, offset int64) ([]userPlaylist, bool, error) {
	target := neBase + "/api/user/playlist?uid=" + url.QueryEscape(uid) +
		"&limit=" + strconv.FormatInt(limit, 10) +
		"&offset=" + strconv.FormatInt(offset, 10)
	body, err := c.simpleGet(target)
	if err != nil {
		return nil, false, err
	}
	j, ok := decodeJSONObject(body)
	list := []userPlaylist{}
	if !ok {
		return list, false, nil
	}
	for _, it := range lget(j, "playlist") {
		p, ok := it.(map[string]any)
		if !ok {
			continue
		}
		creator := ""
		if cm := mget(p, "creator"); cm != nil {
			if v, exists := cm["nickname"]; exists && v != nil {
				creator = strVal(v)
			} else if v, exists := cm["userId"]; exists && v != nil {
				creator = strVal(v)
			}
		}
		id := sget(p, "id")
		list = append(list, userPlaylist{
			id:          id,
			name:        phpTrim(sget(p, "name")),
			cover:       wyHDImage(sget(p, "coverImgUrl")),
			trackCount:  iget(p, "trackCount"),
			playCount:   iget(p, "playCount"),
			creator:     creator,
			description: sget(p, "description"),
			isLike:      iget(p, "specialType") == 5,
			link:        "https://music.163.com/playlist?id=" + id,
		})
	}
	return list, phpBool(j["more"]), nil
}

// normalizeTrack mirrors getMusicapi.php::normalizeTrack.
func normalizeTrack(song map[string]any) map[string]any {
	artists := []string{}
	for _, a := range lget(song, "ar") {
		am, ok := a.(map[string]any)
		if !ok {
			continue
		}
		name := phpTrim(sget(am, "name"))
		if name != "" {
			artists = append(artists, name)
		}
	}
	al := mget(song, "al")
	return map[string]any{
		"id":       song["id"],
		"name":     sget(song, "name"),
		"artists":  strings.Join(artists, "/"),
		"album":    sget(al, "name"),
		"picUrl":   wyHDImage(sget(al, "picUrl")),
		"duration": iget(song, "dt"),
		"mv":       iget(song, "mv"),
	}
}

func normalizePlaylist(playlist map[string]any) map[string]any {
	tracks := []any{}
	for _, it := range lget(playlist, "tracks") {
		song, ok := it.(map[string]any)
		if !ok {
			continue
		}
		tracks = append(tracks, normalizeTrack(song))
	}
	special := iget(playlist, "specialType")
	tags := []any{}
	if t, ok := playlist["tags"].([]any); ok {
		tags = t
	}
	return map[string]any{
		"id":          sget(playlist, "id"),
		"name":        sget(playlist, "name"),
		"coverImgUrl": wyHDImage(sget(playlist, "coverImgUrl")),
		"creator":     sget(mget(playlist, "creator"), "nickname"),
		"trackCount":  iget(playlist, "trackCount"),
		"playCount":   iget(playlist, "playCount"),
		"description": sget(playlist, "description"),
		"specialType": special,
		"is_like":     special == 5,
		"tags":        tags,
		"tracks":      tracks,
	}
}

func trackIDString(t any) string {
	if m, ok := t.(map[string]any); ok {
		if _, exists := m["id"]; exists {
			return sget(m, "id")
		}
		return ""
	}
	return strVal(t)
}

// songsDetailBatch ports getSongsDetailBatch (POST /api/v3/song/detail, 500/batch).
func (c *client) songsDetailBatch(ids []string) []any {
	tracks := []any{}
	for start := 0; start < len(ids); start += 500 {
		end := start + 500
		if end > len(ids) {
			end = len(ids)
		}
		chunk := make(pjArr, 0, end-start)
		for _, id := range ids[start:end] {
			chunk = append(chunk, obj().add("id", phpAtoi(id)))
		}
		cJSON, _ := encodePHP(chunk, false, true)
		body, err := c.simplePost(neBase+"/api/v3/song/detail", "c="+url.QueryEscape(cJSON))
		if err != nil {
			continue
		}
		j, ok := decodeJSONObject(body)
		if !ok {
			continue
		}
		for _, it := range lget(j, "songs") {
			song, ok := it.(map[string]any)
			if !ok {
				continue
			}
			tracks = append(tracks, normalizeTrack(song))
		}
	}
	return tracks
}

// playlistDetail ports getPlaylistDetail; nil result means "not found".
func (c *client) playlistDetail(playlistID string) (map[string]any, error) {
	var info map[string]any
	var trackIDs []string

	body, err1 := c.simplePost(neBase+"/api/v6/playlist/detail",
		"id="+url.QueryEscape(playlistID)+"&n=100000&s=8")
	if err1 == nil {
		if j, ok := decodeJSONObject(body); ok {
			if pl := mget(j, "playlist"); pl != nil {
				info = normalizePlaylist(pl)
				trackCount := iget(pl, "trackCount")
				for _, t := range lget(pl, "trackIds") {
					trackIDs = append(trackIDs, trackIDString(t))
				}
				if trackCount == 0 || int64(len(lget(info, "tracks"))) >= trackCount {
					return info, nil
				}
			}
		}
	}

	if info == nil {
		body, err := c.simplePost(neBase+"/api/v6/playlist/detail", "id="+url.QueryEscape(playlistID))
		if err != nil {
			return nil, err
		}
		j, ok := decodeJSONObject(body)
		if !ok {
			return nil, nil
		}
		pl := mget(j, "playlist")
		if pl == nil {
			return nil, nil
		}
		info = normalizePlaylist(pl)
		for _, t := range lget(pl, "trackIds") {
			trackIDs = append(trackIDs, trackIDString(t))
		}
	}

	if len(trackIDs) > 0 {
		info["tracks"] = c.songsDetailBatch(trackIDs)
		return info, nil
	}
	// 方式三 iterates the (empty) trackIds list, so info is returned unchanged.
	return info, nil
}

// playlistLight 只要歌单元信息 + 曲目 id 序列，不逐首取详情。
//
// 大歌单（实测 742 首）走 playlistDetail 要把 700 多个 id 按 500 一批打
// /api/v3/song/detail，几秒钟才有结果；客户端导入时想先把封面/歌名亮出来，
// 只需要这一次 detail 请求，剩下来的曲目按页往回要。
func (c *client) playlistLight(playlistID string) (map[string]any, []string, error) {
	body, err := c.simplePost(neBase+"/api/v6/playlist/detail",
		"id="+url.QueryEscape(playlistID)+"&n=100000&s=8")
	if err != nil {
		return nil, nil, err
	}
	j, ok := decodeJSONObject(body)
	if !ok {
		return nil, nil, fmt.Errorf("网易云返回的不是 JSON")
	}
	pl := mget(j, "playlist")
	if pl == nil {
		return nil, nil, nil
	}
	ids := make([]string, 0, 256)
	for _, t := range lget(pl, "trackIds") {
		if id := trackIDString(t); id != "" {
			ids = append(ids, id)
		}
	}
	return normalizePlaylist(pl), ids, nil
}

// fetchAccountInfo ports fetchAccountInfo (weapi/w/nuser/account/get).
func (c *client) fetchAccountInfo() map[string]any {
	if !c.jar.has("MUSIC_U") {
		return nil
	}
	params, encSecKey, err := weapiFields(obj(), weapiFlags{})
	if err != nil {
		return nil
	}
	body, _, err := c.qrPost(neBase+"/weapi/w/nuser/account/get",
		"params="+url.QueryEscape(params)+"&encSecKey="+url.QueryEscape(encSecKey))
	if err != nil {
		return nil
	}
	j, ok := decodeJSONObject(body)
	if !ok {
		return nil
	}
	profile := mget(j, "profile")
	if profile == nil {
		return nil
	}
	return map[string]any{
		"nickname":  sget(profile, "nickname"),
		"avatarUrl": wyHDImage(sget(profile, "avatarUrl")),
		"uid":       sget(profile, "userId"),
	}
}

// qrPost posts weapi/eapi fields and collects Set-Cookie lines.
func (c *client) qrPost(target, form string) ([]byte, []string, error) {
	resp, err := c.d.Up.DoRetry(c.ctx, upstream.Request{
		Method: http.MethodPost,
		URL:    target,
		Body:   []byte(form),
		Headers: map[string]string{
			"User-Agent":   neUA,
			"Content-Type": "application/x-www-form-urlencoded",
			"Referer":      neRefer,
			"Cookie":       c.jar.header(),
		},
		Timeout: 20 * time.Second,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("扫码接口请求失败: 0")
	}
	if resp.Status != http.StatusOK {
		return nil, nil, fmt.Errorf("扫码接口请求失败: %d", resp.Status)
	}
	return resp.Body, append([]string(nil), resp.Header.Values("Set-Cookie")...), nil
}

type qrKey struct {
	unikey  string
	qrurl   string
	channel string
}

func qrURL(unikey string) string {
	return "https://music.163.com/login?codekey=" + url.QueryEscape(unikey)
}

// loginQrUnikey ports loginQrUnikey: weapi first, eapi fallback.
func (c *client) loginQrUnikey() (qrKey, error) {
	key := newUUID()
	payload := obj().add("type", 1).add("key", key)

	if params, encSecKey, err := weapiFields(payload, weapiFlags{}); err == nil {
		body, _, err := c.qrPost(neBase+"/weapi/login/qrcode/unikey",
			"params="+url.QueryEscape(params)+"&encSecKey="+url.QueryEscape(encSecKey))
		if err == nil {
			if j, ok := decodeJSONObject(body); ok {
				if _, present := j["unikey"]; present {
					u := sget(j, "unikey")
					return qrKey{unikey: u, qrurl: qrURL(u), channel: "weapi"}, nil
				}
			}
		}
	}

	enc, err := eapiParams("/eapi/login/qrcode/unikey", payload)
	if err != nil {
		return qrKey{}, err
	}
	body, _, err := c.qrPost(neIfc+"/eapi/login/qrcode/unikey", "params="+url.QueryEscape(enc))
	if err != nil {
		return qrKey{}, err
	}
	j, ok := decodeJSONObject(body)
	if !ok {
		return qrKey{}, fmt.Errorf("获取二维码失败: %s", string(body))
	}
	if _, present := j["unikey"]; !present {
		text, _ := encodePHP(toPJ(j), true, true)
		return qrKey{}, fmt.Errorf("获取二维码失败: %s", text)
	}
	u := sget(j, "unikey")
	return qrKey{unikey: u, qrurl: qrURL(u), channel: "eapi"}, nil
}

// loginQrCheck ports loginQrCheck + finalizeQrResult.
func (c *client) loginQrCheck(unikey string) (map[string]any, error) {
	payload := obj().add("key", unikey).add("type", 1)
	lastErr := ""

	if params, encSecKey, err := weapiFields(payload, weapiFlags{}); err == nil {
		body, cookies, err := c.qrPost(neBase+"/weapi/login/qrcode/client/login",
			"params="+url.QueryEscape(params)+"&encSecKey="+url.QueryEscape(encSecKey))
		if err == nil {
			if j, ok := decodeJSONObject(body); ok {
				if _, present := j["code"]; present {
					return c.finalizeQr(j, cookies), nil
				}
			}
			lastErr = string(body)
		} else {
			lastErr = err.Error()
		}
	} else {
		lastErr = err.Error()
	}

	enc, err := eapiParams("/eapi/login/qrcode/client/login", payload)
	if err != nil {
		return nil, err
	}
	body, cookies, err := c.qrPost(neIfc+"/eapi/login/qrcode/client/login", "params="+url.QueryEscape(enc))
	if err != nil {
		if lastErr == "" {
			lastErr = err.Error()
		}
		return nil, fmt.Errorf("查询扫码状态失败: %s", lastErr)
	}
	j, ok := decodeJSONObject(body)
	if !ok {
		if lastErr == "" {
			lastErr = string(body)
		}
		return nil, fmt.Errorf("查询扫码状态失败: %s", lastErr)
	}
	if _, present := j["code"]; !present {
		if lastErr == "" {
			lastErr = string(body)
		}
		return nil, fmt.Errorf("查询扫码状态失败: %s", lastErr)
	}
	return c.finalizeQr(j, cookies), nil
}

func (c *client) finalizeQr(j map[string]any, headers []string) map[string]any {
	if intVal(j["code"]) != 803 {
		return j
	}
	var cookies []string
	switch body := j["cookie"].(type) {
	case []any:
		for _, it := range body {
			cookies = append(cookies, strVal(it))
		}
	case string:
		if phpTrim(body) != "" {
			cookies = append(cookies, body)
		}
	}
	if len(cookies) == 0 && len(headers) > 0 {
		cookies = headers
	}
	if len(cookies) > 0 {
		arr := make([]any, len(cookies))
		for i, s := range cookies {
			arr[i] = s
		}
		j["cookie"] = arr
		user := c.fetchUserFromSetCookies(cookies)
		if user != nil {
			if v, ok := user["nickname"]; ok {
				j["nickname"] = v
			}
			if v, ok := user["avatarUrl"]; ok {
				j["avatarUrl"] = v
			}
			if v, ok := user["uid"]; ok {
				j["uid"] = v
			}
		}
	}
	return j
}

func (c *client) fetchUserFromSetCookies(lines []string) map[string]any {
	pairs := []string{}
	for _, line := range lines {
		seg := phpTrim(line)
		if i := strings.IndexByte(seg, ';'); i >= 0 {
			seg = seg[:i]
		}
		seg = phpTrim(seg)
		if seg == "" || !strings.Contains(seg, "=") {
			continue
		}
		pairs = append(pairs, seg)
	}
	if len(pairs) == 0 {
		return nil
	}
	sub := &client{ctx: c.ctx, d: c.d, jar: baseJar().mergeRaw(strings.Join(pairs, "; "))}
	params, encSecKey, err := weapiFields(obj(), weapiFlags{})
	if err != nil {
		return nil
	}
	body, _, err := sub.qrPost(neBase+"/weapi/w/nuser/account/get",
		"params="+url.QueryEscape(params)+"&encSecKey="+url.QueryEscape(encSecKey))
	if err != nil {
		return nil
	}
	j, ok := decodeJSONObject(body)
	if !ok {
		return nil
	}
	profile := mget(j, "profile")
	if profile == nil {
		return nil
	}
	return map[string]any{
		"nickname":  sget(profile, "nickname"),
		"avatarUrl": wyHDImage(sget(profile, "avatarUrl")),
		"uid":       sget(profile, "userId"),
	}
}

// toPJ converts a decoded JSON object back into PHP-encodable form (used for
// json_encode of an error payload).
func toPJ(m map[string]any) *pjObj {
	keys := make([]string, 0, len(m))
	// Preserve a stable order close to upstream insertion; Go maps are
	// unordered, so sort is the only deterministic choice.
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	o := obj()
	for _, k := range keys {
		o.add(k, toPJValue(m[k]))
	}
	return o
}

func toPJValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return toPJ(x)
	case []any:
		arr := make(pjArr, len(x))
		for i, it := range x {
			arr[i] = toPJValue(it)
		}
		return arr
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i
		}
		if f, err := x.Float64(); err == nil {
			return f
		}
		return x.String()
	default:
		return v
	}
}
