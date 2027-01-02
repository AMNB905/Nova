package sy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"ammusic/internal/httpx"
	"ammusic/internal/rankdto"
	"ammusic/internal/upstream"
)

// 排行榜统一接口：
//   GET /qq/api/rank/list  -> {code:200, data:{items:[rankdto.Board]}}
//   GET /qq/api/rank/songs?id=&limit= -> {code:200, data:{id,name,total,items:[...]}}
//   GET /wy/api/rank/list
//   GET /wy/api/rank/songs?id=&limit=
//
// 老的 sy/qq_toplist.php、sy/netease_toplist.php 继续保留，旧版客户端不受影响。

var rankTagRe = regexp.MustCompile(`<[^>]+>`)

func rankFirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func rankCleanText(s string) string {
	s = rankTagRe.ReplaceAllString(s, " ")
	s = strings.ReplaceAll(s, "&nbsp;", " ")
	return strings.Join(strings.Fields(s), " ")
}

func rankHTTPS(raw string) string {
	v := strings.TrimSpace(raw)
	if strings.HasPrefix(v, "//") {
		return "https:" + v
	}
	if strings.HasPrefix(strings.ToLower(v), "http://") {
		return "https://" + v[len("http://"):]
	}
	return v
}

func rankQueryInt(r *http.Request, key string, def int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	return n
}

func rankClamp(n, lo, hi int) int {
	if n < lo {
		return lo
	}
	if n > hi {
		return hi
	}
	return n
}

type qqRankSong struct {
	qqToplistSong
	Rank      int  `json:"rank"`
	RankDelta int  `json:"rankDelta,omitempty"`
	RankNew   bool `json:"rankNew,omitempty"`
}

func (h *handlers) qqRankList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.Fail(w, http.StatusMethodNotAllowed, "GET only")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	boards, err := h.fetchQQRankBoards(ctx)
	if err != nil {
		httpx.Fail(w, http.StatusBadGateway, err.Error())
		return
	}
	httpx.OK200(w, map[string]any{"items": boards})
}

func (h *handlers) fetchQQRankBoards(ctx context.Context) ([]rankdto.Board, error) {
	payload := map[string]any{
		"comm": map[string]any{
			"cv": 4747474, "ct": 24, "format": "json",
			"inCharset": "utf-8", "outCharset": "utf-8", "notice": 0,
			"platform": "yqq.json", "needNewCode": 1, "uin": "0",
			"g_tk_new_20200303": 5381, "g_tk": 5381,
		},
		"topList": map[string]any{
			"module": "musicToplist.ToplistInfoServer",
			"method": "GetAll",
			"param":  map[string]any{},
		},
	}
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("QQ 榜单目录参数错误")
	}
	target := "https://u.y.qq.com/cgi-bin/musicu.fcg?format=json&data=" + url.QueryEscape(string(rawPayload))
	raw, err := h.qqGet(ctx, target, "")
	if err != nil {
		return nil, fmt.Errorf("QQ 榜单目录请求失败: %v", err)
	}
	root, err := qqJSON(raw)
	if err != nil {
		return nil, err
	}
	if getInt(root, "code") != 0 {
		return nil, fmt.Errorf("QQ 榜单目录接口错误: code=%s", qqCodeText(root))
	}
	topList := getMap(root, "topList")
	if topList == nil || getInt(topList, "code") != 0 {
		return nil, fmt.Errorf("QQ 榜单目录接口错误: topList.code=%s", qqCodeText(topList))
	}
	data := getMap(topList, "data")
	groups := getArr(data, "group")
	boards := make([]rankdto.Board, 0, 32)
	seen := map[string]bool{}
	for gi, groupRaw := range groups {
		group := jmap(groupRaw)
		if group == nil {
			continue
		}
		groupName := rankFirstNonEmpty(getStr(group, "groupName"), "QQ 榜单")
		for _, itemRaw := range getArr(group, "toplist") {
			item := jmap(itemRaw)
			if item == nil {
				continue
			}
			if getInt(item, "recType") == 10010 {
				continue
			}
			id := getStr(item, "topId")
			name := strings.TrimSpace(getStr(item, "title"))
			if id == "" || id == "0" || name == "" || seen[id] {
				continue
			}
			seen[id] = true
			total := getInt(item, "totalNum")
			update := strings.TrimSpace(getStr(item, "updateTips"))
			noteParts := make([]string, 0, 2)
			if update != "" {
				noteParts = append(noteParts, update)
			}
			if total > 0 {
				noteParts = append(noteParts, fmt.Sprintf("%d 首", total))
			}
			cover := rankHTTPS(rankFirstNonEmpty(
				getStr(item, "frontPicUrl"),
				getStr(item, "mbFrontPicUrl"),
				getStr(item, "headPicUrl"),
				getStr(item, "mbHeadPicUrl"),
				getStr(item, "musichallPicUrl"),
			))
			boards = append(boards, rankdto.Board{
				ID:              id,
				Name:            name,
				Group:           gi,
				GroupName:       groupName,
				Note:            strings.Join(noteParts, " · "),
				Description:     rankCleanText(getStr(item, "intro")),
				Cover:           cover,
				UpdateFrequency: update,
				TrackCount:      total,
				PlayCount:       int64(getInt(item, "listenNum")),
				UpdatedAt:       strings.TrimSpace(getStr(item, "period")),
			})
		}
	}
	if len(boards) == 0 {
		return nil, fmt.Errorf("QQ 榜单目录为空")
	}
	return boards, nil
}

func (h *handlers) qqRankSongs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.Fail(w, http.StatusMethodNotAllowed, "GET only")
		return
	}
	topid := strings.TrimSpace(r.URL.Query().Get("id"))
	if topid == "" {
		topid = strings.TrimSpace(r.URL.Query().Get("topid"))
	}
	if !isDigits(topid) {
		httpx.Fail(w, http.StatusBadRequest, "id 参数不正确")
		return
	}
	limit := rankClamp(rankQueryInt(r, "limit", 50), 1, 200)
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	items, name, total, err := h.fetchQQRankSongs(ctx, topid, limit)
	if err != nil {
		httpx.Fail(w, http.StatusBadGateway, err.Error())
		return
	}
	httpx.OK200(w, map[string]any{
		"id":    topid,
		"name":  name,
		"total": total,
		"items": items,
	})
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return false
		}
	}
	return true
}

func (h *handlers) fetchQQRankSongs(ctx context.Context, topid string, limit int) ([]qqRankSong, string, int, error) {
	const pageSize = 50
	items := make([]qqRankSong, 0, limit)
	name := ""
	total := 0
	for begin := 0; begin < limit; begin += pageSize {
		num := pageSize
		if limit-begin < num {
			num = limit - begin
		}
		target := fmt.Sprintf(
			"https://c.y.qq.com/v8/fcg-bin/fcg_v8_toplist_cp.fcg?format=json&topid=%s&page=detail&type=top&song_begin=%d&song_num=%d",
			topid, begin, num,
		)
		raw, err := h.qqGet(ctx, target, "")
		if err != nil {
			return nil, "", 0, fmt.Errorf("QQ 榜单歌曲请求失败: %v", err)
		}
		root, err := qqJSON(raw)
		if err != nil {
			return nil, "", 0, err
		}
		if getInt(root, "code") != 0 {
			return nil, "", 0, fmt.Errorf("QQ 榜单歌曲接口错误: code=%s", qqCodeText(root))
		}
		if name == "" {
			name = strings.TrimSpace(getStr(getMap(root, "topinfo"), "ListName"))
		}
		songlist := getArr(root, "songlist")
		if total == 0 {
			total = getInt(root, "total_song")
		}
		for i, entryRaw := range songlist {
			entry := jmap(entryRaw)
			d := getMap(entry, "data")
			mid := getStr(d, "songmid")
			songName := getStr(d, "songname")
			if mid == "" || songName == "" {
				continue
			}
			rank := getInt(entry, "cur_count")
			if rank <= 0 {
				rank = begin + i + 1
			}
			size, bitrate := qqPickSize(int64(getInt(d, "sizeflac")), int64(getInt(d, "size320")), int64(getInt(d, "size128")))
			cover := ""
			if albumMid := getStr(d, "albummid"); albumMid != "" {
				cover = "https://y.qq.com/music/photo_new/T002R500x500M000" + albumMid + ".jpg"
			}
			old := getInt(entry, "old_count")
			delta := 0
			isNew := false
			if old > 0 {
				delta = old - rank
			} else {
				isNew = true
			}
			items = append(items, qqRankSong{
				qqToplistSong: qqToplistSong{
					ID:       mid,
					Name:     songName,
					Artist:   qqArtistText(getArr(d, "singer")),
					Album:    getStr(d, "albumname"),
					Duration: getInt(d, "interval"),
					Size:     size,
					Bitrate:  bitrate,
					Cover:    cover,
					Source:   "qq",
					TopRank:  rank,
					Extra:    qqExtra{SongMID: mid, SongID: getStr(d, "songid"), TopRank: rank},
				},
				Rank:      rank,
				RankDelta: delta,
				RankNew:   isNew,
			})
			if len(items) >= limit {
				break
			}
		}
		if len(songlist) < num || len(items) >= limit {
			break
		}
	}
	if total < len(items) {
		total = len(items)
	}
	if len(items) == 0 {
		return nil, name, total, fmt.Errorf("QQ 榜单 %s 没有歌曲", topid)
	}
	return items, name, total, nil
}

// ---------------- 网易云 ----------------

type neRankSong struct {
	neSong
	Rank      int  `json:"rank"`
	RankDelta int  `json:"rankDelta,omitempty"`
	RankNew   bool `json:"rankNew,omitempty"`
}

func (h *handlers) wyRankList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.Fail(w, http.StatusMethodNotAllowed, "GET only")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	boards, err := h.fetchWYRankBoards(ctx)
	if err != nil {
		httpx.Fail(w, http.StatusBadGateway, err.Error())
		return
	}
	httpx.OK200(w, map[string]any{"items": boards})
}

func (h *handlers) fetchWYRankBoards(ctx context.Context) ([]rankdto.Board, error) {
	resp, err := h.d.Up.Do(ctx, upstream.Request{
		Method: http.MethodGet,
		URL:    "https://music.163.com/api/toplist",
		Headers: map[string]string{
			"Accept":          "*/*",
			"Accept-Language": "zh-CN,zh;q=0.9",
			"Referer":         "https://music.163.com/",
			"User-Agent":      neUA,
		},
		Timeout: 15 * time.Second,
	})
	if err != nil {
		return nil, fmt.Errorf("网易云榜单目录请求失败: %v", err)
	}
	if resp.Status >= 400 {
		return nil, fmt.Errorf("网易云榜单目录请求失败: HTTP %d", resp.Status)
	}
	var root map[string]any
	if err := json.Unmarshal(resp.Body, &root); err != nil || root == nil {
		return nil, fmt.Errorf("网易云榜单目录响应格式无效")
	}
	if getInt(root, "code") != 200 {
		return nil, fmt.Errorf("网易云榜单目录接口错误: code=%d", getInt(root, "code"))
	}
	list := getArr(root, "list")
	buckets := [][]rankdto.Board{{}, {}, {}, {}}
	seen := map[string]bool{}
	cst := time.FixedZone("CST", 8*3600)
	for _, raw := range list {
		item := jmap(raw)
		if item == nil {
			continue
		}
		id := getStr(item, "id")
		name := strings.TrimSpace(getStr(item, "name"))
		if id == "" || id == "0" || name == "" || seen[id] {
			continue
		}
		seen[id] = true
		group, groupName := wyRankGroup(id, name)
		trackCount := getInt(item, "trackCount")
		update := strings.TrimSpace(getStr(item, "updateFrequency"))
		noteParts := make([]string, 0, 2)
		if update != "" {
			noteParts = append(noteParts, update)
		}
		if trackCount > 0 {
			noteParts = append(noteParts, fmt.Sprintf("%d 首", trackCount))
		}
		updatedAt := ""
		if ms := int64(getInt(item, "trackUpdateTime")); ms > 1_000_000_000_000 {
			updatedAt = time.Unix(ms/1000, 0).In(cst).Format("2006-01-02")
		}
		buckets[group] = append(buckets[group], rankdto.Board{
			ID:              id,
			Name:            name,
			Group:           group,
			GroupName:       groupName,
			Note:            strings.Join(noteParts, " · "),
			Description:     strings.TrimSpace(getStr(item, "description")),
			Cover:           rankHTTPS(getStr(item, "coverImgUrl")),
			UpdateFrequency: update,
			TrackCount:      trackCount,
			PlayCount:       int64(getInt(item, "playCount")),
			UpdatedAt:       updatedAt,
		})
	}
	out := make([]rankdto.Board, 0, len(seen))
	for i := range buckets {
		out = append(out, buckets[i]...)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("网易云榜单目录为空")
	}
	return out, nil
}

func wyRankGroup(id, name string) (int, string) {
	switch id {
	case "19723756", "3779629", "2884035", "3778678":
		return 0, "官方榜"
	}
	lower := strings.ToLower(name)
	for _, kw := range []string{"uk排行榜", "billboard", "beatport", "oricon", "nrj", "法国", "日本", "美国", "英国"} {
		if strings.Contains(lower, kw) {
			return 2, "全球榜"
		}
	}
	for _, kw := range []string{
		"网易云", "说唱", "电音", "古典", "acg", "韩语", "日语", "俄语", "越南语", "泰语",
		"摇滚", "民谣", "国风", "欧美", "r&b", "慢摇", "dj", "beat", "网络热歌", "潜力",
		"潮流", "实时热度", "听歌识曲", "赏音", "音乐合伙人", "黑胶", "原创潜力", "荣耀",
		"小天才", "ktv", "动画", "游戏", "vocaloid", "新歌榜", "热歌榜", "原创榜", "飙升榜",
	} {
		if strings.Contains(lower, kw) {
			return 1, "分类榜"
		}
	}
	return 3, "更多榜"
}

func (h *handlers) wyRankSongs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.Fail(w, http.StatusMethodNotAllowed, "GET only")
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if !isDigits(id) {
		httpx.Fail(w, http.StatusBadRequest, "id 参数不正确")
		return
	}
	limit := rankClamp(rankQueryInt(r, "limit", 50), 1, 200)
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	items, name, total, err := h.fetchWYRankSongs(ctx, id, limit)
	if err != nil {
		httpx.Fail(w, http.StatusBadGateway, err.Error())
		return
	}
	httpx.OK200(w, map[string]any{
		"id":    id,
		"name":  name,
		"total": total,
		"items": items,
	})
}

func (h *handlers) fetchWYRankSongs(ctx context.Context, id string, limit int) ([]neRankSong, string, int, error) {
	root, err := h.plainAPI(ctx, "https://music.163.com/api/v6/playlist/detail",
		[][2]string{{"id", id}, {"n", strconv.Itoa(limit)}, {"s", "0"}}, "")
	if err != nil {
		return nil, "", 0, fmt.Errorf("网易云榜单歌曲请求失败: %v", err)
	}
	if code := getInt(root, "code"); code != 200 {
		return nil, "", 0, fmt.Errorf("网易云榜单接口错误: code=%d", code)
	}
	pl := getMap(root, "playlist")
	tracks := getArr(pl, "tracks")
	songs := parseSearchSongs(tracks)
	items := make([]neRankSong, 0, len(songs))
	for i, song := range songs {
		if len(items) >= limit {
			break
		}
		items = append(items, neRankSong{neSong: song, Rank: i + 1})
	}
	if len(items) == 0 {
		return nil, "", 0, fmt.Errorf("网易云榜单 %s 没有歌曲", id)
	}
	total := getInt(pl, "trackCount")
	if total < len(items) {
		total = len(items)
	}
	return items, strings.TrimSpace(getStr(pl, "name")), total, nil
}
