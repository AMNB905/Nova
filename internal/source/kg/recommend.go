package kg

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// 酷狗推荐歌单接口（gateway 转发 specialrec.service/v4/special_recommend）。
//
// 上游真实主机 specialrec.service.kugou.com 的证书不覆盖二级子域，必须经
// gateway.kugou.com 转发；只接受 POST + 完整 JSON body，GET 会返回
// error_code=200101，空对象 body 会返回 HTTP 500。
//
// 签名与识曲同源：query 公共参数按 key 升序拼接后，拼上 POST 的 JSON 原文
// 再一起参与 md5。token 字段在 body 里是「字符串化的 JSON」，不是嵌套对象。
const (
	recommendPath        = "/specialrec.service/v4/special_recommend"
	recommendCallTimeout = 20 * time.Second
	recommendMaxBytes    = 16 << 20
)

// recommendGatewayBase is a var so tests can point it at a local server.
var recommendGatewayBase = "https://gateway.kugou.com"

type recommendOptions struct {
	Page       int
	PageSize   int
	ModuleID   int
	AreaCode   string
	WithTag    int
	WithSong   int
	Sort       int
	CategoryID int
	UGC        int
	IsSelected int
}

func (o recommendOptions) normalized() recommendOptions {
	if o.Page <= 0 {
		o.Page = 1
	}
	if o.PageSize <= 0 {
		o.PageSize = 16
	}
	if o.ModuleID <= 0 {
		o.ModuleID = 15
	}
	if strings.TrimSpace(o.AreaCode) == "" {
		o.AreaCode = "1"
	}
	return o
}

type recommendBody struct {
	AppID             string                  `json:"appid"`
	ClientVer         int                     `json:"clientver"`
	Platform          string                  `json:"platform"`
	ClientTime        int64                   `json:"clienttime"`
	ModuleID          int                     `json:"module_id"`
	Mid               string                  `json:"mid"`
	UserID            string                  `json:"userid"`
	ReqMulti          int                     `json:"req_multi"`
	Page              int                     `json:"page"`
	PageSize          int                     `json:"pagesize"`
	ReturnSpecialFlag int                     `json:"return_special_flag"`
	ReturnMin         int                     `json:"return_min"`
	ReturnMax         int                     `json:"return_max"`
	Session           string                  `json:"session"`
	Key               string                  `json:"key"`
	ThemeLastShowTime int64                   `json:"theme_last_showtime"`
	APIVer            int                     `json:"apiver"`
	FakeM             string                  `json:"fakem"`
	OwnAds            map[string]any          `json:"own_ads"`
	SpecialRecommend  recommendSpecialSection `json:"special_recommend"`
	Token             string                  `json:"token"`
}

type recommendSpecialSection struct {
	WithTag    int    `json:"withtag"`
	WithSong   int    `json:"withsong"`
	Sort       int    `json:"sort"`
	CategoryID int    `json:"categoryid"`
	UGC        int    `json:"ugc"`
	IsSelected int    `json:"is_selected"`
	AreaCode   string `json:"area_code"`
}

type recommendRawTag struct {
	TagName string `json:"tag_name"`
	Name    string `json:"name"`
}

type recommendRawPlaylist struct {
	SpecialID     flexString        `json:"specialid"`
	SpecialName   string            `json:"specialname"`
	Intro         string            `json:"intro"`
	SingerName    string            `json:"singername"`
	NickName      string            `json:"nickname"`
	PlayCount     flexInt           `json:"play_count"`
	CollectCount  flexInt           `json:"collectcount"`
	ImgURL        string            `json:"imgurl"`
	Pic           string            `json:"pic"`
	FlexibleCover string            `json:"flexible_cover"`
	Tags          []recommendRawTag `json:"tags"`
	ABTags        []recommendRawTag `json:"abtags"`
}

type recommendResult struct {
	HASNext     flexInt                `json:"has_next"`
	Session     string                 `json:"session"`
	SpecialList []recommendRawPlaylist `json:"special_list"`
}

// recommendPlaylistItem 是返回给客户端的标准歌单结构，字段与 App 的
// OnlinePlaylist 解析保持一致；recommend 上游没有总曲目数，TrackCount 保持 0。
type recommendPlaylistItem struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Cover        string   `json:"cover,omitempty"`
	PlayCount    int      `json:"playCount,omitempty"`
	CollectCount int      `json:"collectCount,omitempty"`
	Creator      string   `json:"creator,omitempty"`
	Description  string   `json:"description,omitempty"`
	Tags         []string `json:"tags,omitempty"`
}

type recommendAPIError struct {
	Code int
	Msg  string
}

func (e *recommendAPIError) Error() string {
	if e.Msg != "" {
		return fmt.Sprintf("酷狗推荐歌单暂时不可用：%s（code=%d）", e.Msg, e.Code)
	}
	return fmt.Sprintf("酷狗推荐歌单暂时不可用（code=%d）", e.Code)
}

// recommendPlaylists 拉取推荐歌单：优先使用当前账号登录态，上游拒绝登录态
// （例如概念版 token 配 appid=1005）时自动降级为匿名请求，匿名仍可拿到少量推荐。
func (s *service) recommendPlaylists(ctx context.Context, cookie string, opt recommendOptions) (*recommendResult, error) {
	opt = opt.normalized()
	userID, token := "0", ""
	if auth, err := kugouAuth(cookie); err == nil {
		u := strings.TrimSpace(auth.UserID)
		t := strings.TrimSpace(auth.Token)
		if u != "" && t != "" {
			userID, token = u, t
		}
	}
	res, err := s.recommendPlaylistsOnce(ctx, cookie, opt, userID, token)
	if err != nil && userID != "0" && ctx.Err() == nil {
		if anon, aerr := s.recommendPlaylistsOnce(ctx, cookie, opt, "0", ""); aerr == nil {
			return anon, nil
		}
	}
	return res, err
}

func (s *service) recommendPlaylistsOnce(ctx context.Context, cookie string, opt recommendOptions, userID, token string) (*recommendResult, error) {
	mid, dfid, uuid := recognizeDevice(cookie)
	now := time.Now().Unix()
	clientTime := strconv.FormatInt(now, 10)
	clientVerNum, _ := strconv.Atoi(recognizeClientVer)
	tokenJSON, err := json.Marshal(map[string]string{"token": token})
	if err != nil {
		return nil, fmt.Errorf("酷狗推荐歌单参数无效")
	}
	bodyObj := recommendBody{
		AppID:             recognizeAppID,
		ClientVer:         clientVerNum,
		Platform:          "android",
		ClientTime:        now,
		ModuleID:          opt.ModuleID,
		Mid:               mid,
		UserID:            userID,
		ReqMulti:          0,
		Page:              opt.Page,
		PageSize:          opt.PageSize,
		ReturnSpecialFlag: -1,
		ReturnMin:         0,
		ReturnMax:         0,
		Session:           "",
		Key:               md5HexText(recognizeAppID + recognizeSecret + recognizeClientVer + clientTime),
		ThemeLastShowTime: 0,
		APIVer:            0,
		FakeM:             "",
		OwnAds:            map[string]any{},
		SpecialRecommend: recommendSpecialSection{
			WithTag:    opt.WithTag,
			WithSong:   opt.WithSong,
			Sort:       opt.Sort,
			CategoryID: opt.CategoryID,
			UGC:        opt.UGC,
			IsSelected: opt.IsSelected,
			AreaCode:   opt.AreaCode,
		},
		Token: string(tokenJSON),
	}
	body, err := json.Marshal(bodyObj)
	if err != nil {
		return nil, fmt.Errorf("酷狗推荐歌单参数无效")
	}
	params := map[string]string{
		"appid":      recognizeAppID,
		"clienttime": clientTime,
		"clientver":  recognizeClientVer,
		"dfid":       dfid,
		"fakem":      "",
		"mid":        mid,
		"uuid":       uuid,
	}
	rawURL := recommendGatewayBase + recommendPath + "?" + recognizeSignQuery(params, body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("酷狗推荐歌单请求失败：%s", err.Error())
	}
	req.Header.Set("User-Agent", recognizeUserAgent)
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("clienttime", clientTime)
	req.Header.Set("mid", mid)
	req.Header.Set("dfid", dfid)
	resp, err := s.rankHTTPClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("酷狗推荐歌单请求失败：%s", err.Error())
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, recommendMaxBytes))
	if err != nil {
		return nil, fmt.Errorf("酷狗推荐歌单读取响应失败：%s", err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("酷狗推荐歌单请求失败（HTTP %d）", resp.StatusCode)
	}
	var env rankEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("酷狗推荐歌单响应格式无效")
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
		return nil, &recommendAPIError{Code: code, Msg: msg}
	}
	var out recommendResult
	if err := json.Unmarshal(env.Data, &out); err != nil {
		return nil, fmt.Errorf("酷狗推荐歌单响应格式无效")
	}
	if out.SpecialList == nil {
		out.SpecialList = []recommendRawPlaylist{}
	}
	return &out, nil
}

func recommendTagNames(tags []recommendRawTag) []string {
	names := make([]string, 0, len(tags))
	seen := make(map[string]struct{}, len(tags))
	for _, tag := range tags {
		name := strings.TrimSpace(firstNonEmpty(tag.TagName, tag.Name))
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	return names
}

func recommendPlaylistItems(list []recommendRawPlaylist) []recommendPlaylistItem {
	items := make([]recommendPlaylistItem, 0, len(list))
	for _, raw := range list {
		id := strings.TrimSpace(string(raw.SpecialID))
		if id == "" {
			continue
		}
		name := kgClean(raw.SpecialName)
		if name == "" {
			name = "未命名歌单"
		}
		cover := kgArtwork(firstNonEmpty(raw.ImgURL, raw.FlexibleCover, raw.Pic))
		tags := recommendTagNames(raw.Tags)
		if len(tags) == 0 {
			tags = recommendTagNames(raw.ABTags)
		}
		items = append(items, recommendPlaylistItem{
			ID:           id,
			Name:         name,
			Cover:        cover,
			PlayCount:    int(raw.PlayCount),
			CollectCount: int(raw.CollectCount),
			Creator:      kgClean(firstNonEmpty(raw.NickName, raw.SingerName)),
			Description:  kgClean(raw.Intro),
			Tags:         tags,
		})
	}
	return items
}
