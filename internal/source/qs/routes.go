package qs

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"ammusic/internal/cache"
	"ammusic/internal/climax"
	"ammusic/internal/httpx"
)

// feed 拼页参数：上游一次 6 首，最多并行 8 批（48 首），够 60 首上限用一半多。
const (
	feedPageSize = 6
	maxFeedPages = 8
)

var rangeRe = regexp.MustCompile(`(?i)bytes=(\d*)-(\d*)`)

func (c *client) resultCacheKey(endpoint string, r *http.Request, cookieSnapshot string) string {
	return cache.ResultKey("qs:"+endpoint,
		cache.QueryFingerprint(r.URL.Query()),
		cache.CredentialFingerprint(cookieSnapshot),
		cache.CredentialFingerprint(c.deviceID),
		cache.CredentialFingerprint(c.signerURL),
		cache.CredentialFingerprint(c.signerToken),
		cache.CredentialFingerprint(c.apiBase),
	)
}

type healthData struct {
	OK     bool   `json:"ok"`
	Cookie string `json:"cookie"`
	Signer string `json:"signer"`
}

type urlData struct {
	URL        string `json:"url"`
	Quality    string `json:"quality"`
	Preview    bool   `json:"preview"`
	DurationMs int64  `json:"durationMs"`
}

type streamInfoData struct {
	URL        string `json:"url"`
	Key        string `json:"key"`
	Quality    string `json:"quality"`
	Preview    bool   `json:"preview"`
	DurationMs int64  `json:"durationMs"`
}

func (c *client) handleHealth(w http.ResponseWriter, r *http.Request) {
	cookie := c.readCookie()
	data := healthData{OK: true, Cookie: "missing", Signer: "token-off"}
	if cookie != "" {
		data.Cookie = "loaded"
	}
	if c.streamTokenOn() {
		data.Signer = "token-on"
	}
	httpx.OK200(w, data)
}

func (c *client) handleSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	if q == "" {
		httpx.Fail(w, http.StatusBadRequest, "q required")
		return
	}
	limit := 20
	if raw, ok := r.URL.Query()["limit"]; ok && len(raw) > 0 {
		limit = phpInt(raw[0])
		if limit < 1 {
			limit = 1
		}
		if limit > 60 {
			limit = 60
		}
	}
	if r.Method == http.MethodGet {
		cookieSnapshot := c.readCookie()
		cache.ServeJSONResult(r.Context(), c.kv, c.resultCacheKey("search", r, cookieSnapshot), cache.ResultTTL, w, func(ctx context.Context, out http.ResponseWriter) {
			c.serveSearch(out, r.WithContext(withQSCookie(ctx, cookieSnapshot)), q, limit)
		})
		return
	}
	c.serveSearch(w, r, q, limit)
}

func (c *client) serveSearch(w http.ResponseWriter, r *http.Request, q string, limit int) {
	tracks, err := c.search(r.Context(), q, limit)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	httpx.OK200(w, tracks)
}

func (c *client) handleFeed(w http.ResponseWriter, r *http.Request) {
	playedRaw := strings.TrimSpace(r.URL.Query().Get("played"))
	played := make([]string, 0, 8)
	if playedRaw != "" {
		for _, id := range strings.Split(playedRaw, ",") {
			if id != "" {
				played = append(played, id)
			}
		}
	}
	session := 1
	if raw := r.URL.Query().Get("session"); raw != "" {
		session = phpInt(raw)
	}
	if session < 1 {
		session = 1
	}

	// 上游 feed/song-tab 一次只给 6 首，而且 session 决定是哪一批。
	// 这里按客户端要的条数并行取多批（session、session+1…）拼一页，
	// 客户端拿 next_session 接着取，避免自己 +1 造成大面积重叠。
	n := 30
	if raw := r.URL.Query().Get("n"); raw != "" {
		n = phpInt(raw)
	}
	if n <= 0 {
		n = 30
	}
	if n > 60 {
		n = 60
	}
	pages := (n + feedPageSize - 1) / feedPageSize
	if pages < 1 {
		pages = 1
	}
	if pages > maxFeedPages {
		pages = maxFeedPages
	}

	type pageOut struct {
		res feedResult
		err error
	}
	outs := make([]pageOut, pages)
	var wg sync.WaitGroup
	for i := 0; i < pages; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			res, err := c.feed(r.Context(), played, session+i)
			outs[i] = pageOut{res: res, err: err}
		}(i)
	}
	wg.Wait()

	tracks := make([]trackItem, 0, n)
	seen := make(map[string]struct{}, n)
	hasMore := false
	var firstErr error
	for _, o := range outs {
		if o.err != nil {
			if firstErr == nil {
				firstErr = o.err
			}
			continue
		}
		if o.res.HasMore {
			hasMore = true
		}
		for _, t := range o.res.Tracks {
			if _, dup := seen[t.ID]; dup {
				continue
			}
			seen[t.ID] = struct{}{}
			tracks = append(tracks, t)
		}
	}
	// 一批都取不到才报错；部分失败就用拿到的这些，别让整页变错误页
	if len(tracks) == 0 && firstErr != nil {
		httpx.Fail(w, http.StatusInternalServerError, firstErr.Error())
		return
	}
	if len(tracks) > n {
		tracks = tracks[:n]
	}
	httpx.JSON(w, http.StatusOK, httpx.Envelope{Code: 200, Data: feedResult{
		Tracks:      tracks,
		HasMore:     hasMore,
		NextSession: session + pages,
	}})
}

func (c *client) handleStreamInfo(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if !trackIDRe.MatchString(id) {
		httpx.Fail(w, http.StatusBadRequest, "id required")
		return
	}
	model, err := c.videoModelFor(r.Context(), id)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	entry, err := pickEntry(model.list, r.URL.Query().Get("q"))
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	meta := entryMeta(entry, model)
	auth := encryptAuth(entry)
	if auth == "" {
		httpx.Fail(w, http.StatusBadGateway, "no spade_a")
		return
	}
	key, err := qcKeyBytesFromPlayAuth(auth)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	httpx.JSON(w, http.StatusOK, httpx.Envelope{Code: 200, Data: streamInfoData{
		URL:        jsonValueString(entry["main_url"]),
		Key:        hex.EncodeToString(key),
		Quality:    meta.quality,
		Preview:    meta.preview,
		DurationMs: meta.trackDurationMs,
	}})
}

func (c *client) handleURL(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if !trackIDRe.MatchString(id) {
		httpx.Fail(w, http.StatusBadRequest, "id required")
		return
	}
	url, meta, err := c.streamURLFor(r.Context(), id, r.URL.Query().Get("q"), selfBase(r))
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	httpx.JSON(w, http.StatusOK, httpx.Envelope{Code: 200, Data: urlData{
		URL:        url,
		Quality:    meta.quality,
		Preview:    meta.preview,
		DurationMs: meta.streamDurationMs,
	}})
}

func (c *client) handleLyric(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if !trackIDRe.MatchString(id) {
		httpx.Fail(w, http.StatusBadRequest, "id required")
		return
	}
	if r.Method == http.MethodGet {
		cookieSnapshot := c.readCookie()
		cache.ServeJSONResult(r.Context(), c.kv, c.resultCacheKey("lyric", r, cookieSnapshot), cache.ResultTTL, w, func(ctx context.Context, out http.ResponseWriter) {
			c.serveLyric(out, r.WithContext(withQSCookie(ctx, cookieSnapshot)), id)
		})
		return
	}
	c.serveLyric(w, r, id)
}

func (c *client) serveLyric(w http.ResponseWriter, r *http.Request, id string) {
	ly, err := c.lyric(r.Context(), id)
	if err != nil {
		// 没有歌词是正常业务分支（纯音乐/未上架歌词）：给 200 空词，
		// App 端按「暂无歌词」处理，也不再在网关日志里留成对的 500。
		if strings.Contains(err.Error(), "no lyric") {
			httpx.JSON(w, http.StatusOK, httpx.Envelope{Code: 200, Data: lyricResult{
				Type: "none",
			}})
			return
		}
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	httpx.JSON(w, http.StatusOK, httpx.Envelope{Code: 200, Data: ly})
}

func (c *client) handleStream(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	q := r.URL.Query().Get("q")
	if !trackIDRe.MatchString(id) {
		httpx.Fail(w, http.StatusBadRequest, "id required")
		return
	}
	if !c.checkStreamAuth(id, q, r.URL.Query().Get("e"), r.URL.Query().Get("s")) {
		httpx.Fail(w, http.StatusForbidden, "bad signature")
		return
	}
	meta, err := c.ensureDecoded(r.Context(), id, q)
	if err != nil {
		httpx.Fail(w, http.StatusBadGateway, err.Error())
		return
	}
	c.serveAudio(w, r, meta.path, meta)
}

func (c *client) handleClimax(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if !trackIDRe.MatchString(id) {
		httpx.Fail(w, http.StatusBadRequest, "id required")
		return
	}
	if r.Method == http.MethodGet {
		cookieSnapshot := c.readCookie()
		cache.ServeJSONResult(r.Context(), c.kv, c.resultCacheKey("climax", r, cookieSnapshot), cache.ResultTTL, w, func(ctx context.Context, out http.ResponseWriter) {
			c.serveClimax(out, r.WithContext(withQSCookie(ctx, cookieSnapshot)), id)
		})
		return
	}
	c.serveClimax(w, r, id)
}

func (c *client) serveClimax(w http.ResponseWriter, r *http.Request, id string) {
	ctx := r.Context()
	q := r.URL.Query()
	name := strings.TrimSpace(q.Get("name"))
	artist := strings.TrimSpace(q.Get("artist"))
	var durationMs int64
	if raw := strings.TrimSpace(q.Get("durationMs")); raw != "" {
		if v := phpInt(raw); v > 0 {
			durationMs = int64(v)
		}
	}
	var point climax.Point
	// track_v2 carries the signed-in track's own chorus object, so an id alone
	// is enough to obtain the start time without a search request.
	if j, err := c.getTrack(ctx, id); err == nil {
		if tr := asMap(j["track"]); tr != nil {
			if t := c.toTrack(tr); t.ID != "" {
				if t.ClimaxStartMs > 0 {
					point = climax.Point{StartMs: t.ClimaxStartMs, EndMs: t.ClimaxEndMs}
				}
				if t.Name != "" {
					name = t.Name
				}
				if t.Artist != "" {
					artist = t.Artist
				}
				if t.DurationMs > 0 {
					durationMs = t.DurationMs
				}
			}
		}
	}
	// Search fallback when track_v2 is unavailable but metadata was supplied.
	if point.StartMs <= 0 && name != "" {
		keyword := strings.TrimSpace(name + " " + artist)
		if tracks, err := c.search(ctx, keyword, 10); err == nil {
			for _, t := range tracks {
				if t.ID != id {
					continue
				}
				if t.ClimaxStartMs > 0 {
					point = climax.Point{StartMs: t.ClimaxStartMs, EndMs: t.ClimaxEndMs}
				}
				if artist == "" {
					artist = t.Artist
				}
				if durationMs <= 0 {
					durationMs = t.DurationMs
				}
				break
			}
		}
	}
	if name != "" && artist != "" {
		// Qishui's chorus usually has only a start time. An exact cross-source
		// match can supply the full interval; keep Qishui's own start when the
		// two starts are close, or use the full match when Qishui had none.
		if cross, ok := climax.LookupKugouByMeta(ctx, name, artist, durationMs); ok {
			if !climax.HasPoint(point) {
				point = cross
			} else if !climax.HasRange(point) && cross.EndMs > point.StartMs {
				delta := cross.StartMs - point.StartMs
				if delta < 0 {
					delta = -delta
				}
				if delta <= 3000 {
					point.EndMs = cross.EndMs
				}
			}
		}
	}
	if climax.HasPoint(point) {
		httpx.OK200(w, point)
		return
	}
	httpx.OK200(w, nil)
}

func handleNotFound(w http.ResponseWriter, r *http.Request) {
	httpx.Fail(w, http.StatusNotFound, "not found")
}

// selfBase reconstructs the scheme://host<mount dir> the PHP script would see
// in $_SERVER (prefix included, e.g. https://host/Music/qs).
func selfBase(r *http.Request) string {
	scheme := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
	if scheme == "" {
		if r.TLS != nil {
			scheme = "https"
		} else {
			scheme = "http"
		}
	}
	host := r.Host
	if host == "" {
		host = "localhost"
	}
	p := r.URL.Path
	dir := ""
	if i := strings.LastIndex(p, "/api/"); i >= 0 {
		dir = p[:i]
	} else {
		dir = path.Dir(p)
		if dir == "/" || dir == "." {
			dir = ""
		}
	}
	dir = strings.TrimRight(dir, "/\\")
	return scheme + "://" + host + dir
}

// serveAudio mirrors serveFileWithRange: byte ranges, HEAD, exact headers.
func (c *client) serveAudio(w http.ResponseWriter, r *http.Request, filePath string, meta streamMeta) {
	fi, err := os.Stat(filePath)
	if err != nil || fi.IsDir() {
		httpx.Fail(w, http.StatusInternalServerError, "cache file unreadable")
		return
	}
	size := fi.Size()

	h := w.Header()
	h.Set("Accept-Ranges", "bytes")
	h.Set("X-Qishui-Quality", meta.quality)
	h.Set("X-Qishui-Codec", meta.codec)
	preview := "false"
	if meta.preview {
		preview = "true"
	}
	h.Set("X-Qishui-Preview", preview)
	h.Set("X-Qishui-Duration-Ms", strconv.FormatInt(meta.streamDurationMs, 10))
	h.Set("Content-Type", "application/octet-stream")

	start := int64(0)
	end := size - 1
	status := http.StatusOK
	if rangeHeader := r.Header.Get("Range"); rangeHeader != "" {
		if m := rangeRe.FindStringSubmatch(rangeHeader); m != nil {
			if m[1] != "" {
				start = int64(phpInt(m[1]))
			}
			if m[2] != "" {
				if e := int64(phpInt(m[2])); e < size-1 {
					end = e
				}
			}
			if m[1] == "" && m[2] != "" {
				start = size - int64(phpInt(m[2]))
				if start < 0 {
					start = 0
				}
			}
			if start > end || start >= size {
				h.Set("Content-Range", "bytes */"+strconv.FormatInt(size, 10))
				httpx.Fail(w, http.StatusRequestedRangeNotSatisfiable, "range not satisfiable")
				return
			}
			status = http.StatusPartialContent
			h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
		}
	}
	h.Set("Content-Length", strconv.FormatInt(end-start+1, 10))
	if r.Method == http.MethodHead {
		w.WriteHeader(status)
		return
	}

	f, err := os.Open(filePath)
	if err != nil {
		w.WriteHeader(status)
		return
	}
	defer f.Close()
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		w.WriteHeader(status)
		return
	}
	w.WriteHeader(status)

	buf := make([]byte, 512*1024)
	remaining := end - start + 1
	flusher, _ := w.(http.Flusher)
	for remaining > 0 {
		n := int64(len(buf))
		if n > remaining {
			n = remaining
		}
		read, readErr := f.Read(buf[:int(n)])
		if read > 0 {
			if _, werr := w.Write(buf[:read]); werr != nil {
				return
			}
			remaining -= int64(read)
		}
		if readErr != nil {
			break
		}
		if flusher != nil {
			flusher.Flush()
		}
	}
}
