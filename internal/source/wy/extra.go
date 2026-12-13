package wy

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"ammusic/internal/cache"
	"ammusic/internal/httpx"
	"ammusic/internal/upstream"
)

// ---------------------------------------------------------------------------
// Standalone scripts (hot.php / suggest.php / keyword.php) use common.php:
// a different UA, JSON_UNESCAPED_* encoding, uppercase encSecKey hex and no
// outgoing cookies.
// ---------------------------------------------------------------------------

func (rt *router) webGET(r *http.Request, target string) (*upstream.Response, error) {
	headers := map[string]string{
		"User-Agent": neWebUA,
		"Referer":    neBase + "/",
		"Accept":     "application/json",
	}
	if ck := rt.loginCookie(r); ck != "" {
		headers["Cookie"] = ck
	}
	return rt.d.Up.DoRetry(r.Context(), upstream.Request{
		Method:  http.MethodGet,
		URL:     target,
		Headers: headers,
		Timeout: 12 * time.Second,
	})
}

// webPost posts weapi fields the way common.php::weapi_post does.
func (rt *router) webPost(r *http.Request, path string, payload *pjObj) ([]byte, error) {
	params, encSecKey, err := weapiFields(payload, weapiFlags{
		unescapedUnicode: true,
		unescapedSlashes: true,
		uppercaseHex:     true,
	})
	if err != nil {
		return nil, err
	}
	resp, err := rt.d.Up.DoRetry(r.Context(), upstream.Request{
		Method: http.MethodPost,
		URL:    neBase + path,
		Body: []byte("params=" + url.QueryEscape(params) +
			"&encSecKey=" + url.QueryEscape(encSecKey)),
		Headers: map[string]string{
			"User-Agent":   neWebUA,
			"Referer":      neBase + "/",
			"Accept":       "application/json",
			"Content-Type": "application/x-www-form-urlencoded",
		},
		Timeout: 12 * time.Second,
	})
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// ---------------------------------------------------------------------------
// /hot.php
// ---------------------------------------------------------------------------

type hotItem struct {
	Rank     int    `json:"rank"`
	Word     string `json:"word"`
	Hot      any    `json:"hot"`
	IconType int64  `json:"iconType"`
}

type hotOK struct {
	Code  int       `json:"code"`
	Total int       `json:"total"`
	Hots  []hotItem `json:"hots"`
}

type hotFail struct {
	Code    int       `json:"code"`
	Message string    `json:"message"`
	Hots    []hotItem `json:"hots"`
}

func (rt *router) hot(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	if !rt.guard(w, r, "wyhot") {
		return
	}
	load := func(w http.ResponseWriter, r *http.Request) {
		typeParam := httpx.Int(r, "type", 1)
		resp, err := rt.webGET(r, neBase+"/api/search/hot?type="+strconv.Itoa(typeParam))
		hots := []hotItem{}
		code := int64(-1)
		var j map[string]any
		if err == nil {
			if parsed, ok := decodeJSONObject(resp.Body); ok {
				j = parsed
				code = iget(parsed, "code")
			}
		}
		if j == nil || code != 200 {
			// Preserve the legacy HTTP 200 error shape without caching this failure.
			cache.DisableResultCache(w)
			httpx.JSON(w, http.StatusOK, hotFail{Code: int(code), Message: "获取热词失败", Hots: hots})
			return
		}
		for i, it := range lget(mget(j, "result"), "hots") {
			h, ok := it.(map[string]any)
			if !ok {
				continue
			}
			hot := h["third"]
			hots = append(hots, hotItem{Rank: i + 1, Word: sget(h, "first"), Hot: hot, IconType: iget(h, "iconType")})
		}
		httpx.JSON(w, http.StatusOK, hotOK{Code: 200, Total: len(hots), Hots: hots})
	}
	if r.Method != http.MethodGet {
		load(&statusRewriteWriter{ResponseWriter: w, from: http.StatusBadGateway, to: http.StatusOK}, r)
		return
	}
	key := cache.ResultKey("wy:hot", cache.QueryFingerprint(r.URL.Query()))
	cache.ServeJSONResult(r.Context(), rt.d.KV, key, cache.ResultTTL, &statusRewriteWriter{ResponseWriter: w, from: http.StatusBadGateway, to: http.StatusOK},
		func(ctx context.Context, out http.ResponseWriter) { load(out, r.WithContext(ctx)) })
}

type statusRewriteWriter struct {
	http.ResponseWriter
	from int
	to   int
}

func (w *statusRewriteWriter) WriteHeader(status int) {
	if status == w.from {
		status = w.to
	}
	w.ResponseWriter.WriteHeader(status)
}

// ---------------------------------------------------------------------------
// /suggest.php
// ---------------------------------------------------------------------------

type suggestPick struct {
	ID     any    `json:"id"`
	Name   string `json:"name"`
	Artist any    `json:"artist"`
	Album  any    `json:"album"`
}

type suggestResult struct {
	Songs   []suggestPick `json:"songs"`
	Artists []suggestPick `json:"artists"`
	Albums  []suggestPick `json:"albums"`
	Order   []any         `json:"order"`
}

type suggestOK struct {
	Code    int           `json:"code"`
	Keyword string        `json:"keyword"`
	Result  suggestResult `json:"result"`
}

type suggestFail struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Result  any    `json:"result"`
}

func pickSuggest(x map[string]any) suggestPick {
	var artist any
	if am := mget(x, "artist"); am != nil {
		if _, ok := am["name"]; ok {
			artist = am["name"]
		}
	}
	if artist == nil {
		if arr := lget(x, "artists"); len(arr) > 0 {
			if am, ok := arr[0].(map[string]any); ok {
				if _, exists := am["name"]; exists {
					artist = am["name"]
				}
			}
		}
	}
	var album any
	if am := mget(x, "album"); am != nil {
		if _, ok := am["name"]; ok {
			album = am["name"]
		}
	}
	return suggestPick{ID: x["id"], Name: sget(x, "name"), Artist: artist, Album: album}
}

func (rt *router) suggest(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	kw := httpx.Q(r, "s")
	if kw == "" {
		httpx.JSON(w, http.StatusOK, suggestFail{Code: -1, Message: "缺少关键词 s", Result: nil})
		return
	}
	limit := httpx.Int(r, "limit", 10)
	payload := obj().add("s", kw).add("limit", limit)
	body, err := rt.webPost(r, "/weapi/search/suggest/web", payload)
	if err != nil {
		httpx.JSON(w, http.StatusOK, suggestFail{Code: -1, Message: err.Error(), Result: nil})
		return
	}
	j, ok := decodeJSONObject(body)
	if !ok {
		httpx.JSON(w, http.StatusOK, suggestFail{Code: -1, Message: "联想失败", Result: nil})
		return
	}
	if iget(j, "code") != 200 {
		msg := sget(j, "message")
		if msg == "" {
			msg = "联想失败"
		}
		httpx.JSON(w, http.StatusOK, suggestFail{Code: int(iget(j, "code")), Message: msg, Result: nil})
		return
	}
	res := mget(j, "result")
	out := suggestResult{Songs: []suggestPick{}, Artists: []suggestPick{}, Albums: []suggestPick{}, Order: []any{}}
	for _, it := range lget(res, "songs") {
		if m, ok := it.(map[string]any); ok {
			out.Songs = append(out.Songs, pickSuggest(m))
		}
	}
	for _, it := range lget(res, "artists") {
		if m, ok := it.(map[string]any); ok {
			out.Artists = append(out.Artists, pickSuggest(m))
		}
	}
	for _, it := range lget(res, "albums") {
		if m, ok := it.(map[string]any); ok {
			out.Albums = append(out.Albums, pickSuggest(m))
		}
	}
	if order, ok := res["order"].([]any); ok {
		out.Order = order
	}
	httpx.JSON(w, http.StatusOK, suggestOK{Code: 200, Keyword: kw, Result: out})
}

// ---------------------------------------------------------------------------
// /keyword.php
// ---------------------------------------------------------------------------

type keywordData struct {
	ShowKeyword string `json:"showKeyword"`
	RealKeyword string `json:"realKeyword"`
	SearchType  any    `json:"searchType"`
	Action      any    `json:"action"`
}

type keywordOK struct {
	Code int          `json:"code"`
	Data *keywordData `json:"data"`
}

type keywordFail struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data"`
}

func (rt *router) keyword(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	body, err := rt.webPost(r, "/weapi/search/defaultkeyword/get", obj())
	if err != nil {
		httpx.JSON(w, http.StatusOK, keywordFail{Code: -1, Message: err.Error(), Data: nil})
		return
	}
	j, ok := decodeJSONObject(body)
	if !ok {
		httpx.JSON(w, http.StatusOK, keywordFail{Code: -1, Message: "获取默认词失败", Data: nil})
		return
	}
	if iget(j, "code") != 200 {
		msg := sget(j, "message")
		if msg == "" {
			msg = "获取默认词失败"
		}
		httpx.JSON(w, http.StatusOK, keywordFail{Code: int(iget(j, "code")), Message: msg, Data: nil})
		return
	}
	d := mget(j, "data")
	searchType := any(1)
	action := any(0)
	if v, exists := d["searchType"]; exists && v != nil {
		searchType = v
	}
	if v, exists := d["action"]; exists && v != nil {
		action = v
	}
	httpx.JSON(w, http.StatusOK, keywordOK{Code: 200, Data: &keywordData{
		ShowKeyword: sget(d, "showKeyword"),
		RealKeyword: sget(d, "realkeyword"),
		SearchType:  searchType,
		Action:      action,
	}})
}
