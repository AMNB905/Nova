package kg

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// 酷狗排行榜接口（gateway.kugou.com 的 ocean/v6 等路径）。
//
// 签名与识曲同源：md5(secret + 按 key 升序拼接的 k=v + secret)，不做 URL 编码；
// 公共参数 appid/clientver/clienttime/mid/dfid/uuid 全部参与签名。
// userid 与 token 必须同时携带或同时省略——只带 userid 时 rank/song 会报 20018。
const (
	rankListPath    = "/ocean/v6/rank/list"
	rankInfoPath    = "/ocean/v6/rank/info"
	rankSongPath    = "/ocean/v6/rank/song"
	rankVolsPath    = "/ocean/v5/rank/info_mixed"
	rankCallTimeout = 20 * time.Second
	rankSongMaxPage = 50
	rankSongMaxSize = 5000
)

// rankGatewayBase is a var so tests can point it at a local server.
var rankGatewayBase = "https://gateway.kugou.com"

// rankClassifyNames 是榜单分类码的中文名（由线上榜单分布归纳）。
var rankClassifyNames = map[string]string{
	"1": "综合热门",
	"2": "地区",
	"3": "人群特色",
	"4": "海外语种",
	"5": "曲风流派",
}

type rankEnvelope struct {
	Status    int             `json:"status"`
	ErrorCode int             `json:"error_code"`
	ErrCode   int             `json:"errcode"`
	Data      json.RawMessage `json:"data"`
	Msg       string          `json:"msg"`
	ErrMsg    string          `json:"errmsg"`
}

type rankAPIError struct {
	Code int
	Msg  string
}

func (e *rankAPIError) Error() string {
	if e.Msg != "" {
		return fmt.Sprintf("酷狗排行榜暂时不可用：%s（code=%d）", e.Msg, e.Code)
	}
	return fmt.Sprintf("酷狗排行榜暂时不可用（code=%d）", e.Code)
}

// rankBaseParams 组装排行榜公共参数；只有 userid/token 成对存在时才带上。
func rankBaseParams(cookie string) map[string]string {
	mid, dfid, uuid := recognizeDevice(cookie)
	params := map[string]string{
		"appid":      recognizeAppID,
		"clienttime": strconv.FormatInt(time.Now().Unix(), 10),
		"clientver":  recognizeClientVer,
		"dfid":       dfid,
		"mid":        mid,
		"uuid":       uuid,
	}
	if auth, err := kugouAuth(cookie); err == nil {
		uid := strings.TrimSpace(auth.UserID)
		token := strings.TrimSpace(auth.Token)
		if uid != "" && token != "" {
			params["userid"] = uid
			params["token"] = token
		}
	}
	return params
}

func (s *service) rankHTTPClient() *http.Client {
	if s != nil && s.client != nil {
		return s.client
	}
	return &http.Client{Timeout: rankCallTimeout}
}

// rankDo 发起一次带签名的排行榜请求并校验响应信封。
func (s *service) rankDo(ctx context.Context, path string, params map[string]string) (json.RawMessage, error) {
	q := recognizeSignQuery(params, nil)
	rawURL := rankGatewayBase + path + "?" + q
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", recognizeUserAgent)
	resp, err := s.rankHTTPClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("酷狗排行榜请求失败：%s", err.Error())
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, fmt.Errorf("酷狗排行榜读取响应失败：%s", err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("酷狗排行榜请求失败（HTTP %d）", resp.StatusCode)
	}
	var env rankEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("酷狗排行榜响应格式无效")
	}
	if env.ErrorCode != 0 || env.ErrCode != 0 {
		code := env.ErrorCode
		if code == 0 {
			code = env.ErrCode
		}
		msg := ""
		var dataMsg string
		if err := json.Unmarshal(env.Data, &dataMsg); err == nil {
			msg = strings.TrimSpace(dataMsg)
		}
		if msg == "" {
			msg = strings.TrimSpace(firstNonEmpty(env.Msg, env.ErrMsg))
		}
		return nil, &rankAPIError{Code: code, Msg: msg}
	}
	return env.Data, nil
}

type rankListData struct {
	Timestamp flexInt           `json:"timestamp"`
	Total     flexInt           `json:"total"`
	Info      []json.RawMessage `json:"info"`
}

type rankSongPageData struct {
	Timestamp flexInt           `json:"timestamp"`
	Total     flexInt           `json:"total"`
	Info      []json.RawMessage `json:"info"`
}

// rankList 拉取榜单列表（parent_id=0 时为顶层全部榜单）。
func (s *service) rankList(ctx context.Context, cookie string, page, pageSize int, parentID string) (*rankListData, error) {
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 200
	}
	parentID = strings.TrimSpace(parentID)
	if parentID == "" {
		parentID = "0"
	}
	params := rankBaseParams(cookie)
	params["page"] = strconv.Itoa(page)
	params["pagesize"] = strconv.Itoa(pageSize)
	params["parent_id"] = parentID
	data, err := s.rankDo(ctx, rankListPath, params)
	if err != nil {
		return nil, err
	}
	var out rankListData
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("酷狗榜单列表解析失败")
	}
	if out.Info == nil {
		out.Info = []json.RawMessage{}
	}
	return &out, nil
}

// rankInfo 拉取单个榜单的基础信息（原始 JSON，字段随榜单类型变化）。
func (s *service) rankInfo(ctx context.Context, cookie, rankID string) (json.RawMessage, error) {
	if strings.TrimSpace(rankID) == "" {
		return nil, fmt.Errorf("rankid is required")
	}
	params := rankBaseParams(cookie)
	params["rankid"] = rankID
	return s.rankDo(ctx, rankInfoPath, params)
}

// rankSongs 拉取榜内歌曲；rankCID 非空时拉取指定往期期数。
func (s *service) rankSongs(ctx context.Context, cookie, rankID string, page, pageSize int, rankCID string) (*rankSongPageData, error) {
	if strings.TrimSpace(rankID) == "" {
		return nil, fmt.Errorf("rankid is required")
	}
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 30
	}
	params := rankBaseParams(cookie)
	params["rankid"] = rankID
	params["page"] = strconv.Itoa(page)
	params["pagesize"] = strconv.Itoa(pageSize)
	if strings.TrimSpace(rankCID) != "" {
		params["rank_cid"] = rankCID
	}
	data, err := s.rankDo(ctx, rankSongPath, params)
	if err != nil {
		return nil, err
	}
	var out rankSongPageData
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("酷狗榜单歌曲解析失败")
	}
	if out.Info == nil {
		out.Info = []json.RawMessage{}
	}
	return &out, nil
}

// rankVols 拉取榜单的往期期数树（年 → 期）。
func (s *service) rankVols(ctx context.Context, cookie, rankID string) (json.RawMessage, error) {
	if strings.TrimSpace(rankID) == "" {
		return nil, fmt.Errorf("rankid is required")
	}
	params := rankBaseParams(cookie)
	params["rankid"] = rankID
	return s.rankDo(ctx, rankVolsPath, params)
}

// rankSongsAll 顺序翻页拉取整个榜单（maxSongs <= 0 表示不限）。
func (s *service) rankSongsAll(ctx context.Context, cookie, rankID, rankCID string, maxSongs int) ([]json.RawMessage, int, error) {
	const pageSize = 100
	all := make([]json.RawMessage, 0)
	total := 0
	for page := 1; ; page++ {
		res, err := s.rankSongs(ctx, cookie, rankID, page, pageSize, rankCID)
		if err != nil {
			return nil, total, err
		}
		total = int(res.Total)
		all = append(all, res.Info...)
		if len(res.Info) < pageSize {
			break
		}
		if maxSongs > 0 && len(all) >= maxSongs {
			all = all[:maxSongs]
			break
		}
		if total > 0 && len(all) >= total {
			break
		}
		if len(all) >= rankSongMaxSize || page >= rankSongMaxPage {
			break
		}
	}
	return all, total, nil
}
