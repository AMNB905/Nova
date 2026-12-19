package kg

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"ammusic/internal/httpx"
)

// Kugou fingerprint / song recognition (听歌识曲) protocol constants.
//
// Signature: md5(secret + sorted(k=v, no URL encoding) + rawBody + secret).
// Main endpoint: POST gateway.kugou.com/fingerprint.service/v1|v2/music_trackid_mulit
// with a raw 16k mono s16le PCM body; params live in the query string.
const (
	recognizeAppID          = "1005"
	recognizeClientVer      = "22000"
	recognizeSecret         = "OIlwieks28dk2k092lksi2UIkp"
	recognizeAreaCode       = "1"
	recognizeDefaultMid     = "180234400871757855467178613882849393054"
	recognizeDefaultDfid    = "3wf6lr1AA65i2fgTOx3dYRXa"
	recognizeDefaultUUID    = "6a5673c1-fe8a-4768-971f-55f3e410d277"
	recognizeUserAgent      = "Android712-AndroidPhone-22000-130-0-wifi"
	recognizeMaxBodyBytes   = 8 << 20
	recognizeDefaultTimeout = 30 * time.Second
)

// Upstream bases are vars so tests can point them at a local server.
var (
	recognizeGatewayBase     = "https://gateway.kugou.com/fingerprint.service"
	recognizeFingerprintBase = "https://fingerprint.service.kugou.com"
	recognizeLinkEndpoint    = "https://gateway.kugou.com/fplink/v1/links_recognition"
)

// recognizeSong is one song entry returned by the fingerprint service. Numeric
// fields are numbers in some responses and strings in others, so they use
// flexible JSON types.
type recognizeSong struct {
	SongName       string              `json:"songname"`
	SingerName     string              `json:"singername"`
	SongID         flexString          `json:"songid"`
	MixSongID      flexString          `json:"mixsongid"`
	ScID           flexString          `json:"scid"`
	WideScID       flexString          `json:"wide_scid"`
	AlbumID        flexString          `json:"album_id"`
	Hash128        string              `json:"hash_128"`
	Hash320        string              `json:"hash_320"`
	HashFlac       string              `json:"hash_flac"`
	HashHigh       string              `json:"hash_high"`
	HashHit        string              `json:"hash_hit"`
	SongNameSuffix string              `json:"songNameSuffix"`
	Privilege      flexInt             `json:"privilege"`
	IsPublish      flexInt             `json:"is_publish"`
	Hit            flexInt             `json:"hit"`
	FpHit          flexInt             `json:"FpHit"`
	PeakHit        flexInt             `json:"PeakHit"`
	Similary       string              `json:"similary"`
	TimeLength128  flexInt             `json:"timelength_128"`
	TimeLength320  flexInt             `json:"timelength_320"`
	FileSize128    flexInt             `json:"filesize_128"`
	FileSize320    flexInt             `json:"filesize_320"`
	PublishDate    string              `json:"publish_date"`
	Source         string              `json:"source"`
	AuthorName     string              `json:"author_name"`
	Album          recognizeAlbumList  `json:"album"`
	Authors        recognizeAuthorList `json:"authors"`
}

// recognizeAlbumList accepts both a JSON array and a single JSON object
// (upstream returns "album":{...} for some songs).
type recognizeAlbumList []recognizeAlbum

func (l *recognizeAlbumList) UnmarshalJSON(b []byte) error {
	s := bytes.TrimSpace(b)
	if len(s) == 0 || bytes.Equal(s, []byte("null")) {
		*l = nil
		return nil
	}
	if s[0] == '[' {
		var arr []recognizeAlbum
		if err := json.Unmarshal(s, &arr); err != nil {
			return nil
		}
		*l = arr
		return nil
	}
	if s[0] == '{' {
		var one recognizeAlbum
		if err := json.Unmarshal(s, &one); err != nil {
			return nil
		}
		*l = recognizeAlbumList{one}
		return nil
	}
	*l = nil
	return nil
}

// recognizeAuthorList accepts both a JSON array and a single JSON object.
type recognizeAuthorList []recognizeAuthor

func (l *recognizeAuthorList) UnmarshalJSON(b []byte) error {
	s := bytes.TrimSpace(b)
	if len(s) == 0 || bytes.Equal(s, []byte("null")) {
		*l = nil
		return nil
	}
	if s[0] == '[' {
		var arr []recognizeAuthor
		if err := json.Unmarshal(s, &arr); err != nil {
			return nil
		}
		*l = arr
		return nil
	}
	if s[0] == '{' {
		var one recognizeAuthor
		if err := json.Unmarshal(s, &one); err != nil {
			return nil
		}
		*l = recognizeAuthorList{one}
		return nil
	}
	*l = nil
	return nil
}

type recognizeAlbum struct {
	AlbumID   string `json:"albumid"`
	AlbumName string `json:"albumname"`
	Img       string `json:"img"`
}

type recognizeAuthor struct {
	AuthorID   string `json:"author_id"`
	AuthorName string `json:"author_name"`
}

// flexString accepts either a JSON string or a JSON number.
type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "null" || s == "" {
		*f = ""
		return nil
	}
	if strings.HasPrefix(s, "\"") {
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		*f = flexString(v)
		return nil
	}
	*f = flexString(s)
	return nil
}

// flexInt accepts either a JSON number or a numeric JSON string.
type flexInt int

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "null" || s == "" {
		*f = 0
		return nil
	}
	if strings.HasPrefix(s, "\"") {
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			*f = 0
			return nil
		}
		*f = flexInt(n)
		return nil
	}
	var n int
	if err := json.Unmarshal(b, &n); err != nil {
		return nil
	}
	*f = flexInt(n)
	return nil
}

type recognizeResult struct {
	PcmSecond string          `json:"pcm_second"`
	Status    int             `json:"status"`
	Songs     []recognizeSong `json:"songs"`
}

type recognizeHistoryItem struct {
	AddTime  flexString      `json:"add_time"`
	LogID    flexString      `json:"logid"`
	SongInfo json.RawMessage `json:"song_info"`
}

type recognizeHistoryVersion struct {
	SongCount int `json:"song_count"`
	Version   int `json:"version"`
}

type recognizeExtModule struct {
	Module string          `json:"module"`
	Data   json.RawMessage `json:"data"`
}

type recognizeLinkResult struct {
	Status  int             `json:"status"`
	Msg     string          `json:"msg"`
	ErrCode int             `json:"errcode"`
	Data    json.RawMessage `json:"data"`
}

type fingerprintEnvelope struct {
	Status    int             `json:"status"`
	ErrorCode int             `json:"error_code"`
	Data      json.RawMessage `json:"data"`
	Msg       string          `json:"msg,omitempty"`
}

type fingerprintAPIError struct {
	Path string
	Code int
	Msg  string
}

func (e *fingerprintAPIError) Error() string {
	if e.Msg != "" {
		return fmt.Sprintf("酷狗识曲失败：%s（code=%d）", e.Msg, e.Code)
	}
	return fmt.Sprintf("酷狗识曲失败（code=%d）", e.Code)
}

// recognizeDevice picks the device fingerprint fields from the stored cookie,
// falling back to the Android client defaults used by the reverse protocol.
func recognizeDevice(cookie string) (mid, dfid, uuid string) {
	fields := cookieMap(cookie)
	mid = firstNonEmpty(fields["kg_mid"], fields["KG_MID"], fields["KUGOU_API_MID"], fields["mid"])
	dfid = firstNonEmpty(fields["kg_dfid"], fields["KG_DFID"], fields["dfid"], fields["DFID"])
	uuid = firstNonEmpty(fields["uuid"], fields["UUID"])
	if mid == "" {
		mid = recognizeDefaultMid
	}
	if dfid == "" || dfid == "-" {
		dfid = recognizeDefaultDfid
	}
	if uuid == "" || uuid == "-" {
		uuid = recognizeDefaultUUID
	}
	return mid, dfid, uuid
}

// recognizeBaseParams builds the common query params shared by all fingerprint
// endpoints. token is omitted only for the anonymous PCM recognition call.
func recognizeBaseParams(cookie string, withToken bool) (map[string]string, error) {
	auth, err := kugouAuth(cookie)
	if err != nil {
		return nil, errors.New("酷狗未登录，无法识曲（请先在后台登录酷狗音乐账号）")
	}
	mid, dfid, uuid := recognizeDevice(cookie)
	params := map[string]string{
		"appid":      recognizeAppID,
		"clienttime": strconv.FormatInt(time.Now().Unix(), 10),
		"clientver":  recognizeClientVer,
		"dfid":       dfid,
		"mid":        mid,
		"uuid":       uuid,
		"userid":     auth.UserID,
	}
	if withToken {
		params["token"] = auth.Token
	}
	return params, nil
}

// recognizeSignQuery appends the signature and encodes params for the URL.
// Signature input is the raw (not URL-encoded) k=v concatenation plus body.
func recognizeSignQuery(params map[string]string, body []byte) string {
	clean := make(map[string]string, len(params))
	for k, v := range params {
		if k == "" || k == "signature" {
			continue
		}
		clean[k] = v
	}
	sig := md5HexText(recognizeSecret + sortedSignText(clean) + string(body) + recognizeSecret)
	values := url.Values{}
	for k, v := range clean {
		values.Set(k, v)
	}
	values.Set("signature", sig)
	return values.Encode()
}

func (s *service) recognizeHTTP() *http.Client {
	if s.recognizeClient != nil {
		return s.recognizeClient
	}
	return &http.Client{Timeout: recognizeDefaultTimeout}
}

// recognizeDo performs one signed fingerprint request and validates the
// {"status":..,"error_code":..,"data":..} envelope.
func (s *service) recognizeDo(ctx context.Context, rawURL string, body []byte, contentType string) (*fingerprintEnvelope, error) {
	var rdr io.Reader
	method := http.MethodGet
	if body != nil {
		method = http.MethodPost
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", recognizeUserAgent)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := s.recognizeHTTP().Do(req)
	if err != nil {
		return nil, fmt.Errorf("酷狗识曲请求失败：%s", err.Error())
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, fmt.Errorf("酷狗识曲读取响应失败：%s", err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("酷狗识曲请求失败（HTTP %d）", resp.StatusCode)
	}
	var env fingerprintEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("酷狗识曲响应格式无效")
	}
	if env.ErrorCode != 0 {
		msg := ""
		var s string
		if err := json.Unmarshal(env.Data, &s); err == nil {
			msg = s
		}
		if msg == "" {
			msg = env.Msg
		}
		return nil, &fingerprintAPIError{Path: "", Code: env.ErrorCode, Msg: msg}
	}
	return &env, nil
}

// recognizePCM calls v1/v2 music_trackid_mulit with raw 16k mono s16le PCM.
func (s *service) recognizePCM(ctx context.Context, cookie string, pcm []byte, version string) (*recognizeResult, error) {
	if len(pcm) == 0 {
		return nil, errors.New("音频数据为空")
	}
	if version == "" {
		version = "v1"
	}
	if version != "v1" && version != "v2" {
		return nil, fmt.Errorf("不支持的识曲版本 %q（仅支持 v1 / v2）", version)
	}
	params, err := recognizeBaseParams(cookie, false)
	if err != nil {
		return nil, err
	}
	params["fpid"] = "0"
	params["include_unpublish"] = "1"
	params["area_code"] = recognizeAreaCode
	if version == "v2" {
		params["format"] = "aac"
	}
	q := recognizeSignQuery(params, pcm)
	u := recognizeGatewayBase + "/" + version + "/music_trackid_mulit?" + q
	env, err := s.recognizeDo(ctx, u, pcm, "application/octet-stream")
	if err != nil {
		return nil, err
	}
	return parseRecognizeEnvelope(env)
}

func parseRecognizeEnvelope(env *fingerprintEnvelope) (*recognizeResult, error) {
	var top struct {
		PcmSecond string `json:"pcm_second"`
		Status    int    `json:"status"`
	}
	if len(env.Data) > 0 {
		_ = json.Unmarshal(env.Data, &top)
	}
	res := &recognizeResult{PcmSecond: top.PcmSecond, Status: env.Status}
	trimmed := bytes.TrimSpace(env.Data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("{}")) {
		return res, nil
	}
	if trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &res.Songs); err != nil {
			return nil, fmt.Errorf("酷狗识曲结果解析失败：%s", err.Error())
		}
	}
	return res, nil
}

// recognizeSecond forwards a native fingerprint slice to v3 music_trackid_second.
func (s *service) recognizeSecond(ctx context.Context, cookie string, fpSlice []byte, fpID int64, fpIndex int) (*fingerprintEnvelope, error) {
	if len(fpSlice) == 0 {
		return nil, errors.New("指纹数据为空")
	}
	params, err := recognizeBaseParams(cookie, true)
	if err != nil {
		return nil, err
	}
	params["fptype"] = "2"
	params["request_type"] = "0"
	params["include_unpublish"] = "1"
	params["fpid"] = strconv.FormatInt(fpID, 10)
	params["fpindex"] = strconv.Itoa(fpIndex)
	params["last"] = "1"
	params["multi_result"] = "1"
	params["area_code"] = recognizeAreaCode
	q := recognizeSignQuery(params, fpSlice)
	u := recognizeFingerprintBase + "/v3/music_trackid_second?" + q
	return s.recognizeDo(ctx, u, fpSlice, "application/octet-stream")
}

// recognizeHistoryList lists the account's recognition history.
func (s *service) recognizeHistoryList(ctx context.Context, cookie string, page, pageSize int) ([]recognizeHistoryItem, error) {
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}
	params, err := recognizeBaseParams(cookie, true)
	if err != nil {
		return nil, err
	}
	params["page"] = strconv.Itoa(page)
	params["pagesize"] = strconv.Itoa(pageSize)
	q := recognizeSignQuery(params, nil)
	env, err := s.recognizeDo(ctx, recognizeGatewayBase+"/v1/history/list?"+q, nil, "")
	if err != nil {
		return nil, err
	}
	var items []recognizeHistoryItem
	if err := json.Unmarshal(env.Data, &items); err != nil {
		return nil, fmt.Errorf("酷狗识曲历史解析失败：%s", err.Error())
	}
	return items, nil
}

// recognizeHistoryVersion returns the history count/version.
func (s *service) recognizeHistoryVersion(ctx context.Context, cookie string) (*recognizeHistoryVersion, error) {
	params, err := recognizeBaseParams(cookie, true)
	if err != nil {
		return nil, err
	}
	q := recognizeSignQuery(params, nil)
	env, err := s.recognizeDo(ctx, recognizeGatewayBase+"/v1/history/version?"+q, nil, "")
	if err != nil {
		return nil, err
	}
	var v recognizeHistoryVersion
	if err := json.Unmarshal(env.Data, &v); err != nil {
		return nil, fmt.Errorf("酷狗识曲历史版本解析失败：%s", err.Error())
	}
	return &v, nil
}

// recognizeMusicExt fetches album/MV/artist module info for a recognized song.
func (s *service) recognizeMusicExt(ctx context.Context, cookie, mixSongID, songCount, authorID, hash string) ([]recognizeExtModule, error) {
	params, err := recognizeBaseParams(cookie, true)
	if err != nil {
		return nil, err
	}
	params["mixsongid"] = mixSongID
	params["song_count"] = songCount
	params["author_id"] = authorID
	params["hash"] = hash
	q := recognizeSignQuery(params, nil)
	env, err := s.recognizeDo(ctx, recognizeGatewayBase+"/v2/music_ext_info?"+q, nil, "")
	if err != nil {
		return nil, err
	}
	var mods []recognizeExtModule
	if err := json.Unmarshal(env.Data, &mods); err != nil {
		return nil, fmt.Errorf("酷狗歌曲扩展信息解析失败：%s", err.Error())
	}
	return mods, nil
}

// recognizeLink resolves a shared link via fplink/v1/links_recognition.
func (s *service) recognizeLink(ctx context.Context, cookie, link string) (*recognizeLinkResult, error) {
	params, err := recognizeBaseParams(cookie, true)
	if err != nil {
		return nil, err
	}
	params["url"] = link
	q := recognizeSignQuery(params, nil)
	env, err := s.recognizeDo(ctx, recognizeLinkEndpoint+"?"+q, nil, "")
	if err != nil {
		var apiErr *fingerprintAPIError
		if errors.As(err, &apiErr) && strings.Contains(apiErr.Msg, "不支持") {
			return &recognizeLinkResult{Status: -1, Msg: apiErr.Msg, ErrCode: apiErr.Code}, nil
		}
		return nil, err
	}
	return &recognizeLinkResult{Status: env.Status, Msg: env.Msg, ErrCode: env.ErrorCode, Data: env.Data}, nil
}

// stripWAV returns the data chunk of a 16-bit PCM WAV, or the input unchanged
// when it is not a RIFF/WAVE container.
func stripWAV(b []byte) ([]byte, error) {
	if len(b) < 44 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return b, nil
	}
	i := 12
	for i+8 <= len(b) {
		id := string(b[i : i+4])
		size := int(binary.LittleEndian.Uint32(b[i+4 : i+8]))
		body := i + 8
		if id == "data" {
			end := body + size
			if end > len(b) || end < body {
				end = len(b)
			}
			return b[body:end], nil
		}
		i = body + size
		if size%2 == 1 {
			i++
		}
	}
	return nil, errors.New("WAV 文件缺少 data 块")
}

func (s *service) ffmpegBinary() string {
	if v := strings.TrimSpace(s.ffmpegPath); v != "" {
		return v
	}
	return "ffmpeg"
}

// recognizeDecodeAudio turns uploaded audio into 16k mono s16le PCM.
//   - 16-bit WAV: strip header directly
//   - raw s16le PCM: pass through (or transcode from sampleRate when provided)
//   - MP3/M4A/FLAC/OGG etc.: decode with ffmpeg
func (s *service) recognizeDecodeAudio(ctx context.Context, body []byte, sampleRate int) ([]byte, error) {
	if sampleRate > 0 {
		return s.recognizeRunFFmpeg(ctx, body, sampleRate)
	}
	if len(body) >= 12 && string(body[0:4]) == "RIFF" && string(body[8:12]) == "WAVE" {
		pcm, err := stripWAV(body)
		if err != nil {
			return nil, err
		}
		return pcm, nil
	}
	if looksLikeRawPCM(body) {
		return body, nil
	}
	return s.recognizeRunFFmpeg(ctx, body, 0)
}

// looksLikeRawPCM guesses whether the body is already raw s16le PCM rather
// than a container/codec stream.
func looksLikeRawPCM(body []byte) bool {
	if len(body) < 3200 || len(body)%2 != 0 {
		return false
	}
	switch {
	case bytes.HasPrefix(body, []byte("ID3")),
		bytes.HasPrefix(body, []byte("RIFF")),
		bytes.HasPrefix(body, []byte("fLaC")),
		bytes.HasPrefix(body, []byte("OggS")),
		bytes.HasPrefix(body, []byte{0xff, 0xfb}),
		bytes.HasPrefix(body, []byte{0xff, 0xf3}),
		bytes.HasPrefix(body, []byte{0xff, 0xf2}):
		return false
	}
	// Compressed/container formats almost never contain the NUL padding that
	// PCM silence produces in the first few KB.
	zero := 0
	n := len(body)
	if n > 4096 {
		n = 4096
	}
	for _, b := range body[:n] {
		if b == 0 {
			zero++
		}
	}
	return zero > 16
}

func (s *service) recognizeRunFFmpeg(ctx context.Context, body []byte, inputSampleRate int) ([]byte, error) {
	cctx, cancel := context.WithTimeout(ctx, recognizeDefaultTimeout)
	defer cancel()
	args := []string{"-hide_banner", "-loglevel", "error"}
	if inputSampleRate > 0 {
		args = append(args, "-f", "s16le", "-ar", strconv.Itoa(inputSampleRate), "-ac", "1")
	}
	args = append(args, "-i", "pipe:0", "-ac", "1", "-ar", "16000", "-f", "s16le", "pipe:1")
	cmd := exec.CommandContext(cctx, s.ffmpegBinary(), args...)
	cmd.Stdin = bytes.NewReader(body)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errBuf.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("音频转码失败：%s", msg)
	}
	if out.Len() == 0 {
		return nil, errors.New("音频转码失败：未解出有效音频")
	}
	return out.Bytes(), nil
}

// readRecognizeBody extracts audio bytes from a multipart upload, an
// audio_base64 query/JSON field, or the raw request body.
func readRecognizeBody(r *http.Request) ([]byte, error) {
	if b := httpx.Body(r); b != nil && len(b) > 0 {
		ctype := strings.ToLower(r.Header.Get("Content-Type"))
		if strings.HasPrefix(ctype, "multipart/form-data") {
			if data, ok := readMultipartAudio(b, r.Header.Get("Content-Type")); ok {
				return data, nil
			}
			return nil, errors.New("上传文件无效（字段名用 file 或 audio）")
		}
		if strings.Contains(ctype, "application/json") {
			var payload struct {
				AudioBase64 string `json:"audio_base64"`
				Audio       string `json:"audio"`
			}
			if json.Unmarshal(b, &payload) == nil {
				src := firstNonEmpty(payload.AudioBase64, payload.Audio)
				if src != "" {
					dec, err := base64.StdEncoding.DecodeString(src)
					if err != nil || len(dec) == 0 {
						return nil, errors.New("audio_base64 解码失败")
					}
					return dec, nil
				}
			}
			return nil, errors.New("缺少音频数据")
		}
		return b, nil
	}
	if v := strings.TrimSpace(r.URL.Query().Get("audio_base64")); v != "" {
		dec, err := base64.StdEncoding.DecodeString(v)
		if err != nil || len(dec) == 0 {
			return nil, errors.New("audio_base64 解码失败")
		}
		return dec, nil
	}
	if r.Body != nil {
		b, err := io.ReadAll(io.LimitReader(r.Body, recognizeMaxBodyBytes+1))
		if err != nil {
			return nil, fmt.Errorf("读取音频失败：%s", err.Error())
		}
		if len(b) > recognizeMaxBodyBytes {
			return nil, errors.New("音频数据过大")
		}
		return b, nil
	}
	return nil, nil
}

func readMultipartAudio(body []byte, contentType string) ([]byte, bool) {
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil || params["boundary"] == "" {
		return nil, false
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
		if filename != "" && (field == "file" || field == "audio") || (field == "file" || field == "audio") {
			data, rerr := io.ReadAll(io.LimitReader(part, recognizeMaxBodyBytes+1))
			part.Close()
			if rerr == nil && len(data) > 0 {
				return data, true
			}
			return nil, false
		}
		part.Close()
	}
	return nil, false
}
