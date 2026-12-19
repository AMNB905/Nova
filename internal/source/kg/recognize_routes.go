package kg

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"ammusic/internal/httpx"
)

// recognizeOK writes the fingerprint API response with the classic
// {"code":0,"msg":"ok","data":...} envelope used by recognize endpoints.
func recognizeOK(w http.ResponseWriter, data any) {
	httpx.JSON(w, http.StatusOK, httpx.ExtraEnvelope{Code: 0, Msg: "ok", Data: data})
}

func recognizeFail(w http.ResponseWriter, err error) {
	if errors.Is(err, context.DeadlineExceeded) {
		httpx.Fail(w, 504, "酷狗识曲超时")
		return
	}
	kgFail(w, 502, err)
}

// handleRecognizeRoute dispatches the Kugou fingerprint / song recognition
// endpoints. It reports whether p matched one of them.
func (s *service) handleRecognizeRoute(w http.ResponseWriter, r *http.Request, p, cookie string) bool {
	ctx := r.Context()
	q := r.URL.Query()
	switch p {
	case "/api/recognize":
		if r.Method != http.MethodPost {
			httpx.Fail(w, 405, "POST only")
			return true
		}
		version := strings.TrimSpace(q.Get("version"))
		if version == "" {
			version = "v1"
		}
		s.handleRecognizeAudio(w, r, cookie, version)
		return true

	case "/api/recognize/v1":
		if r.Method != http.MethodPost {
			httpx.Fail(w, 405, "POST only")
			return true
		}
		s.handleRecognizeAudio(w, r, cookie, "v1")
		return true

	case "/api/recognize/v2":
		if r.Method != http.MethodPost {
			httpx.Fail(w, 405, "POST only")
			return true
		}
		s.handleRecognizeAudio(w, r, cookie, "v2")
		return true

	case "/api/recognize/second":
		if r.Method != http.MethodPost {
			httpx.Fail(w, 405, "POST only")
			return true
		}
		body := httpx.Body(r)
		if len(body) == 0 && r.Body != nil {
			b, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
			if err == nil {
				body = b
			}
		}
		if len(body) == 0 {
			httpx.Fail(w, 400, "请求体为空，请传原生指纹切片字节")
			return true
		}
		fpID, _ := strconv.ParseInt(strings.TrimSpace(q.Get("fpid")), 10, 64)
		fpIndex, _ := strconv.Atoi(strings.TrimSpace(q.Get("fpindex")))
		c, cancel := context.WithTimeout(ctx, recognizeDefaultTimeout)
		defer cancel()
		env, err := s.recognizeSecond(c, cookie, body, fpID, fpIndex)
		if err != nil {
			recognizeFail(w, err)
			return true
		}
		recognizeOK(w, map[string]any{"status": env.Status, "data": json.RawMessage(env.Data)})
		return true

	case "/api/history/list":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return true
		}
		page := httpx.Int(r, "page", 1)
		pageSize := httpx.Int(r, "pagesize", 20)
		c, cancel := context.WithTimeout(ctx, recognizeDefaultTimeout)
		defer cancel()
		items, err := s.recognizeHistoryList(c, cookie, page, pageSize)
		if err != nil {
			recognizeFail(w, err)
			return true
		}
		if items == nil {
			items = []recognizeHistoryItem{}
		}
		recognizeOK(w, map[string]any{
			"page":     page,
			"pagesize": pageSize,
			"count":    len(items),
			"items":    items,
		})
		return true

	case "/api/history/version":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return true
		}
		c, cancel := context.WithTimeout(ctx, recognizeDefaultTimeout)
		defer cancel()
		v, err := s.recognizeHistoryVersion(c, cookie)
		if err != nil {
			recognizeFail(w, err)
			return true
		}
		recognizeOK(w, v)
		return true

	case "/api/music/ext", "/api/music/ext_info":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return true
		}
		hash := strings.TrimSpace(q.Get("hash"))
		if hash == "" {
			httpx.Fail(w, 400, "缺少 hash 参数")
			return true
		}
		mixSongID := strings.TrimSpace(q.Get("mixsongid"))
		if mixSongID == "" {
			httpx.Fail(w, 400, "缺少 mixsongid 参数")
			return true
		}
		songCount := strconv.Itoa(httpx.Int(r, "song_count", 0))
		authorID := strings.TrimSpace(q.Get("author_id"))
		if authorID == "" {
			authorID = "0"
		}
		c, cancel := context.WithTimeout(ctx, recognizeDefaultTimeout)
		defer cancel()
		mods, err := s.recognizeMusicExt(c, cookie, mixSongID, songCount, authorID, hash)
		if err != nil {
			recognizeFail(w, err)
			return true
		}
		if mods == nil {
			mods = []recognizeExtModule{}
		}
		recognizeOK(w, map[string]any{"count": len(mods), "modules": mods})
		return true

	case "/api/link/recognize":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return true
		}
		link := strings.TrimSpace(q.Get("url"))
		if link == "" {
			httpx.Fail(w, 400, "缺少 url 参数")
			return true
		}
		c, cancel := context.WithTimeout(ctx, recognizeDefaultTimeout)
		defer cancel()
		res, err := s.recognizeLink(c, cookie, link)
		if err != nil {
			recognizeFail(w, err)
			return true
		}
		recognizeOK(w, res)
		return true
	}
	return false
}

func (s *service) handleRecognizeAudio(w http.ResponseWriter, r *http.Request, cookie, version string) {
	if version != "v1" && version != "v2" {
		httpx.Fail(w, 400, "version 仅支持 v1 或 v2")
		return
	}
	body, err := readRecognizeBody(r)
	if err != nil {
		httpx.Fail(w, 400, err.Error())
		return
	}
	if len(body) == 0 {
		httpx.Fail(w, 400, "缺少音频：请上传 file 字段、传 audio_base64、或直接把 16k 单声道 s16le PCM / WAV / MP3 作为请求体发送")
		return
	}
	sampleRate := httpx.Int(r, "sample_rate", 0)
	if sampleRate == 0 {
		sampleRate = httpx.Int(r, "sr", 0)
	}
	pcm, err := s.recognizeDecodeAudio(r.Context(), body, sampleRate)
	if err != nil {
		httpx.Fail(w, 400, err.Error())
		return
	}
	c, cancel := context.WithTimeout(r.Context(), recognizeDefaultTimeout)
	defer cancel()
	res, err := s.recognizePCM(c, cookie, pcm, version)
	if err != nil {
		recognizeFail(w, err)
		return
	}
	songs := res.Songs
	if songs == nil {
		songs = []recognizeSong{}
	}
	recognizeOK(w, struct {
		Version   string          `json:"version"`
		Hit       bool            `json:"hit"`
		PcmSecond string          `json:"pcm_second"`
		Status    int             `json:"status"`
		Songs     []recognizeSong `json:"songs"`
	}{
		Version:   version,
		Hit:       len(songs) > 0,
		PcmSecond: res.PcmSecond,
		Status:    res.Status,
		Songs:     songs,
	})
}
