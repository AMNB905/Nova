package qq

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"ammusic/internal/httpx"
)

const (
	recognizeDefaultFp   = 5
	recognizeDefaultType = 1
)

var reRecognizeUin = regexp.MustCompile(`(?:^|;\s*)uin=(o?)(\d+)`)

// recognizeOpt mirrors the $opt array accepted by QQRecognize::recognize.
type recognizeOpt struct {
	isPath        bool
	isPcm         *bool
	nameHint      string
	recognizeType int
	fpType        int
	sessionID     int64
	base64        *bool
}

// recognizeResult carries the fields server.php emits for /api/recognize.
type recognizeResult struct {
	msg  string
	data any
}

func recognizeErr(msg string, data any) recognizeResult {
	return recognizeResult{msg: msg, data: data}
}

// slimCookie mirrors QQRecognize::slimCookie.
func slimCookie(cookieStr string) string {
	keep := map[string]bool{
		"uin": true, "qm_keyst": true, "qqmusic_key": true,
		"tmeLoginType": true, "ptui_loginuin": true, "euin": true,
	}
	pairs := make([]string, 0, 6)
	for _, pair := range strings.Split(cookieStr, ";") {
		pair = strings.TrimSpace(pair)
		eq := strings.IndexByte(pair, '=')
		if eq <= 0 {
			continue
		}
		if keep[strings.TrimSpace(pair[:eq])] {
			pairs = append(pairs, pair)
		}
	}
	if len(pairs) == 0 {
		return cookieStr
	}
	return strings.Join(pairs, "; ")
}

func extractRecognizeUin(cookieStr string) string {
	if m := reRecognizeUin.FindStringSubmatch(cookieStr); m != nil {
		return m[2]
	}
	return "0"
}

// b64Field mirrors QQRecognize::b64: decode only when the strict base64 result
// is valid UTF-8, otherwise keep the raw value.
func b64Field(arr *OObj, key string) any {
	v := arr.get(key)
	if v == nil {
		return nil
	}
	if s, ok := v.(string); ok && s == "" {
		return v
	}
	raw := jstr(v)
	dec, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return raw
	}
	if utf8.Valid(dec) {
		return string(dec)
	}
	return raw
}

// anyList accepts both JSON arrays and objects, like PHP's (array) cast.
func anyList(v any) []any {
	if a, ok := v.(*OArr); ok {
		return a.items
	}
	if o, ok := v.(*OObj); ok {
		items := make([]any, 0, o.length())
		for _, k := range o.keys {
			items = append(items, o.vals[k])
		}
		return items
	}
	return nil
}

// normalizeRecognize mirrors QQRecognize::normalize.
func normalizeRecognize(json *OObj) recognizeResult {
	songs := arrOf()
	for _, sv := range anyList(json.get("songlist")) {
		s := jobj(sv)
		songs.append(objOf(
			"songid", s.get("songid"),
			"songmid", s.get("songmid"),
			"songname", b64Field(s, "songname"),
			"singername", b64Field(s, "singername"),
			"albumname", b64Field(s, "albumname"),
			"albummid", s.get("albummid"),
			"kmid", s.get("kmid"),
			"playtime", s.get("playtime"),
			"size", s.get("size"),
		))
	}
	results := arrOf()
	for _, rv := range anyList(json.get("results")) {
		r := jobj(rv)
		results.append(objOf(
			"id", r.get("id"),
			"inlier", r.get("inlier"),
			"lcs", r.get("lcs"),
			"offset", r.get("offset"),
			"type", r.get("type"),
		))
	}
	data := objOf(
		"hit", songs.length() > 0,
		"songs", songs,
		"results", results,
		"session_id", json.get("session_id"),
		"req_length", json.get("req_length"),
		"fpType", json.get("fpType"),
	)
	return recognizeResult{msg: jstr(json.get("message")), data: data}
}

// commandExists mirrors QQRecognize::commandExists.
func commandExists(cmd string) bool {
	if strings.Contains(cmd, "/") || strings.Contains(cmd, "\\") {
		info, err := os.Stat(cmd)
		if err != nil || info.IsDir() {
			return false
		}
		if runtime.GOOS == "windows" {
			return true
		}
		return info.Mode()&0o111 != 0
	}
	_, err := exec.LookPath(cmd)
	return err == nil
}

// transcodeToPcm mirrors QQRecognize::transcodeToPcm (8kHz/16bit/mono s16le).
func (s *server) transcodeToPcm(ctx context.Context, ffmpeg, src string) string {
	if ffmpeg == "" || !commandExists(ffmpeg) {
		return ""
	}
	f, err := os.CreateTemp("", "qqrec_*")
	if err != nil {
		return ""
	}
	out := f.Name()
	f.Close()
	cmd := exec.CommandContext(ctx, ffmpeg,
		"-y", "-i", src,
		"-f", "s16le", "-acodec", "pcm_s16le", "-ar", "8000", "-ac", "1",
		out)
	var sink bytes.Buffer
	cmd.Stdout = &sink
	cmd.Stderr = &sink
	err = cmd.Run()
	if err != nil {
		_ = os.Remove(out)
		return ""
	}
	if info, err := os.Stat(out); err != nil || info.Size() == 0 {
		_ = os.Remove(out)
		return ""
	}
	return out
}

func (s *server) recognize(ctx context.Context, cookieStr, audio string, opt recognizeOpt) recognizeResult {
	isPath := opt.isPath

	nameHint := opt.nameHint
	if nameHint == "" && isPath {
		nameHint = audio
	}
	var isPcm bool
	if opt.isPcm != nil {
		isPcm = *opt.isPcm
	} else {
		isPcm = strings.ToLower(strings.TrimPrefix(filepath.Ext(nameHint), ".")) == "pcm"
	}

	var pcm string
	if isPath {
		if !isReadableFile(audio) {
			return recognizeErr("音频文件不可读: "+audio, nil)
		}
		if isPcm {
			b, err := os.ReadFile(audio)
			if err != nil {
				return recognizeErr("音频文件不可读: "+audio, nil)
			}
			pcm = string(b)
		} else {
			ffmpeg := "ffmpeg"
			if s.d.Cfg != nil && s.d.Cfg.FFmpegPath != "" {
				ffmpeg = s.d.Cfg.FFmpegPath
			}
			tmp := s.transcodeToPcm(ctx, ffmpeg, audio)
			if tmp == "" {
				return recognizeErr("转码失败（需 ffmpeg，或直接传 8kHz/16bit/mono 的 PCM）", nil)
			}
			b, err := os.ReadFile(tmp)
			_ = os.Remove(tmp)
			if err != nil {
				return recognizeErr("转码失败（需 ffmpeg，或直接传 8kHz/16bit/mono 的 PCM）", nil)
			}
			pcm = string(b)
		}
	} else {
		pcm = audio
	}
	if pcm == "" {
		return recognizeErr("音频数据为空", nil)
	}

	recognizeType := opt.recognizeType
	fpType := opt.fpType
	sessionID := opt.sessionID
	useBase64 := true
	if opt.base64 != nil {
		useBase64 = *opt.base64
	}
	if sessionID <= 0 {
		sessionID = time.Now().UnixMilli()
	}

	target := fmt.Sprintf(
		"https://c6.y.qq.com/youtu/humming/search?sessionid=%d&recognizetype=%d&fpType=%d",
		sessionID, recognizeType, fpType,
	)
	payload := []byte(pcm)
	if useBase64 {
		payload = []byte(base64.StdEncoding.EncodeToString([]byte(pcm)))
	}

	cookie := cookieStr
	uin := extractRecognizeUin(cookie)
	if cookie == "" {
		cookie = "uin=o" + uin
	}
	cookie = slimCookie(cookie)
	headers := map[string]string{
		"Cookie":       cookie,
		"QQUIN":        uin,
		"uid":          uin,
		"source":       "spr_qqmusic_android",
		"Accept":       "*/*",
		"Content-Type": "application/x-www-form-urlencoded",
	}

	resp, err := s.do(ctx, "POST", target, payload, headers, true, 0, false)
	if err != nil {
		return recognizeErr("请求失败: "+err.Error(), nil)
	}
	if resp.Status != 200 {
		return recognizeErr(fmt.Sprintf("请求失败: http request failed: status %d", resp.Status), nil)
	}
	json, ok := decodeObj(resp.Body)
	if !ok {
		body := resp.Body
		if len(body) > 500 {
			body = body[:500]
		}
		return recognizeErr("响应非 JSON", objOf("body", string(body)))
	}
	return normalizeRecognize(json)
}

func isReadableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	f.Close()
	return true
}

// saveMultipartAudio extracts a file/audio part into a temp file (PHP hands
// the uploaded tmp_name to the transcoder).
func saveMultipartAudio(body []byte, contentType string) (path, name string, hadFiles, matched bool) {
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil || params["boundary"] == "" {
		return "", "", false, false
	}
	mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			break
		}
		field := part.FormName()
		filename := part.FileName()
		if filename != "" || field == "file" || field == "audio" {
			hadFiles = true
		}
		if !matched && filename != "" && (field == "file" || field == "audio") {
			f, err := os.CreateTemp("", "qqrec_up_*")
			if err == nil {
				_, err = io.Copy(f, part)
				f.Close()
				if err == nil {
					path = f.Name()
					name = filename
					matched = true
				} else {
					_ = os.Remove(f.Name())
				}
			}
		}
		part.Close()
	}
	return path, name, hadFiles, matched
}

func (s *server) handleRecognize(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	body := httpx.Body(r)
	if body == nil && r.Body != nil {
		b, err := io.ReadAll(io.LimitReader(r.Body, 64<<20))
		if err == nil {
			body = b
		}
	}
	ctype := r.Header.Get("Content-Type")

	var audio string
	var uploadPath string
	isPath := false
	nameHint := ""
	var isPcm *bool

	hasAudio := false
	if strings.HasPrefix(strings.ToLower(ctype), "multipart/form-data") {
		path, name, hadFiles, matched := saveMultipartAudio(body, ctype)
		if hadFiles {
			if !matched {
				httpx.Fail(w, 400, "上传文件无效（字段名用 file 或 audio）")
				return
			}
			audio, uploadPath, isPath, nameHint = path, path, true, name
			hasAudio = true
		}
	}
	if !hasAudio {
		if v := httpx.Q(r, "path"); v != "" {
			audio = v
			isPath = true
			nameHint = v
			hasAudio = true
		} else if v := httpx.Q(r, "audio_base64"); v != "" {
			dec, err := base64.StdEncoding.DecodeString(v)
			if err != nil || len(dec) == 0 {
				httpx.Fail(w, 400, "audio_base64 解码失败")
				return
			}
			audio = string(dec)
			pcm := true
			isPcm = &pcm
			hasAudio = true
		} else if len(body) > 0 && !strings.Contains(strings.ToLower(ctype), "json") {
			audio = string(body)
			pcm := true
			isPcm = &pcm
			hasAudio = true
		}
	}
	if !hasAudio {
		httpx.Fail(w, 400, "缺少音频：请用 file 字段上传、或传 path / audio_base64 / 原始 body")
		return
	}
	if uploadPath != "" {
		defer os.Remove(uploadPath)
	}

	opt := recognizeOpt{
		isPath:        isPath,
		isPcm:         isPcm,
		nameHint:      nameHint,
		recognizeType: recognizeDefaultType,
		fpType:        recognizeDefaultFp,
		sessionID:     0,
	}
	if queryHas(r, "recognizetype") {
		opt.recognizeType = queryInt(r, "recognizetype")
	}
	if queryHas(r, "fptype") {
		opt.fpType = queryInt(r, "fptype")
	}
	if queryHas(r, "sessionid") {
		opt.sessionID = int64(queryInt(r, "sessionid"))
	}
	if v := httpx.Q(r, "pcm"); v != "" {
		pcm := queryInt(r, "pcm") != 0
		opt.isPcm = &pcm
	}
	if queryHas(r, "base64") {
		b64 := queryInt(r, "base64") != 0
		opt.base64 = &b64
	}

	result := s.recognize(ctx, s.cookieText(ctx), audio, opt)
	httpx.JSON(w, http.StatusOK, objOf(
		"code", 0,
		"msg", result.msg,
		"data", result.data,
	))
}
