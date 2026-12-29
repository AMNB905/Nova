package wy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"ammusic/internal/httpx"
)

// 网易云歌手模块。来源：C:\逆向\netease-api\internal\netease\artist.go。
//
// 可用通道：
//   - 搜索：/api/v1/search/get?type=100（明文）
//   - 主页头部：/api/artist/head/info/get（明文，头像/封面/身份/简介/视频数）
//   - 详情：/api/v1/artist/{id}（明文，热门歌曲）
//   - 粉丝/作品数：/api/artist/follow/count/get、/api/artist/song/count（明文）
//   - 专辑：/api/artist/albums/{id}（明文）
//   - 歌曲：/weapi/v1/artist/songs（必须 weapi 加密）
//
// 头像 CDN 支持 ?param=WxH；这里只接受数字 y 数字，避免把任意串拼进 URL。

const (
	wyArtistHead       = "/api/artist/head/info/get"
	wyArtistFollow     = "/api/artist/follow/count/get"
	wyArtistSongCount  = "/api/artist/song/count"
	wyArtistDetailPath = "/api/v1/artist/"
	wyArtistAlbumsPath = "/api/artist/albums/"
	wyArtistSongsPath  = "/weapi/v1/artist/songs"
	wySearchArtistPath = "/api/v1/search/get"
)

type artistRank struct {
	Rank int `json:"rank"`
	Type int `json:"type"`
}

type artistStats struct {
	CntSong    int `json:"cnt_song"`
	CntCompose int `json:"cnt_compose"`
	CntLyric   int `json:"cnt_lyric"`
}

type artistProfile struct {
	ID         int64        `json:"id"`
	Name       string       `json:"name"`
	Alias      []string     `json:"alias,omitempty"`
	Trans      string       `json:"trans,omitempty"`
	Avatar     string       `json:"avatar"`
	Cover      string       `json:"cover,omitempty"`
	Brief      string       `json:"brief,omitempty"`
	Identities []string     `json:"identities,omitempty"`
	MusicSize  int          `json:"music_size"`
	AlbumSize  int          `json:"album_size"`
	MVSize     int          `json:"mv_size"`
	VideoCount int          `json:"video_count"`
	FansCount  int64        `json:"fans_count"`
	IsFollow   bool         `json:"is_follow"`
	Rank       *artistRank  `json:"rank,omitempty"`
	Stats      *artistStats `json:"stats,omitempty"`
	WikiURL    string       `json:"wiki_url,omitempty"`
}

type artistSearchItem struct {
	ID        int64    `json:"id"`
	Name      string   `json:"name"`
	Alias     []string `json:"alias,omitempty"`
	Avatar    string   `json:"avatar"`
	AlbumSize int      `json:"album_size"`
	MusicSize int      `json:"music_size"`
	Brief     string   `json:"brief,omitempty"`
}

type artistSearchOut struct {
	Total   int                `json:"total"`
	HasMore bool               `json:"has_more"`
	Artists []artistSearchItem `json:"artists"`
}

type artistAlbum struct {
	ID          int64    `json:"id"`
	Name        string   `json:"name"`
	Alias       []string `json:"alias,omitempty"`
	Cover       string   `json:"cover"`
	PublishDate string   `json:"publish_date,omitempty"`
	Company     string   `json:"company,omitempty"`
	Size        int      `json:"size"`
	Type        string   `json:"type,omitempty"`
	SubType     string   `json:"sub_type,omitempty"`
	Artists     []string `json:"artists,omitempty"`
}

type artistAlbumsOut struct {
	ArtistID int64         `json:"artist_id"`
	Total    int           `json:"total"`
	HasMore  bool          `json:"has_more"`
	Albums   []artistAlbum `json:"albums"`
}

type artistSongItem struct {
	trackOut
	Qualities []string `json:"qualities"`
	HasMV     bool     `json:"has_mv"`
	IsVIP     bool     `json:"is_vip"`
}

type artistSongsOut struct {
	ArtistID int64            `json:"artist_id"`
	Total    int              `json:"total"`
	HasMore  bool             `json:"has_more"`
	Songs    []artistSongItem `json:"songs"`
}

type artistDetailOut struct {
	Artist artistProfile    `json:"artist"`
	Songs  []artistSongItem `json:"hot_songs"`
}

type artistHomeOut struct {
	Artist  artistProfile    `json:"artist"`
	Albums  []artistAlbum    `json:"albums"`
	Songs   []artistSongItem `json:"songs"`
	HasMore bool             `json:"albums_has_more"`
}

func wyQuery(path string, kv map[string]string) string {
	if len(kv) == 0 {
		return path
	}
	q := url.Values{}
	for k, v := range kv {
		q.Set(k, v)
	}
	return path + "?" + q.Encode()
}

func wyResize(rawURL, size string) string {
	rawURL = forceHTTPS(strings.TrimSpace(rawURL))
	if rawURL == "" {
		return ""
	}
	base := rawURL
	if i := strings.IndexByte(base, '?'); i >= 0 {
		base = base[:i]
	}
	return base + "?param=" + size
}

func wyArtistPicSize(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "1500y1500"
	}
	ok := true
	parts := strings.Split(raw, "y")
	if len(parts) != 2 {
		ok = false
	}
	for _, p := range parts {
		if p == "" || len(p) > 4 {
			ok = false
			break
		}
		for _, c := range p {
			if c < '0' || c > '9' {
				ok = false
				break
			}
		}
	}
	if !ok {
		return "1500y1500"
	}
	return raw
}

func artistID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	raw := strings.TrimSpace(httpx.Q(r, "id"))
	if raw == "" {
		raw = strings.TrimSpace(httpx.Q(r, "artist_id"))
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		httpx.Fail(w, http.StatusBadRequest, "缺少歌手 id")
		return 0, false
	}
	return id, true
}

func (rt *router) wyArtistGET(r *http.Request, path string, out any) error {
	resp, err := rt.webGET(r, neBase+path)
	if err != nil {
		return err
	}
	if resp.Status != http.StatusOK {
		return fmt.Errorf("歌手接口 HTTP %d", resp.Status)
	}
	if err := json.Unmarshal(resp.Body, out); err != nil {
		return fmt.Errorf("歌手接口返回无法解析: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// 搜索
// ---------------------------------------------------------------------------

func (rt *router) searchArtists(r *http.Request, q string, limit, offset int) (*artistSearchOut, error) {
	target := wyQuery(wySearchArtistPath, map[string]string{
		"s": q, "type": "100", "limit": strconv.Itoa(limit), "offset": strconv.Itoa(offset),
	})
	var res struct {
		Code   int `json:"code"`
		Result struct {
			ArtistCount int `json:"artistCount"`
			Artists     []struct {
				ID        int64    `json:"id"`
				Name      string   `json:"name"`
				PicURL    string   `json:"picUrl"`
				Alias     []string `json:"alias"`
				AlbumSize int      `json:"albumSize"`
				MusicSize int      `json:"musicSize"`
				BriefDesc string   `json:"briefDesc"`
			} `json:"artists"`
		} `json:"result"`
	}
	if err := rt.wyArtistGET(r, target, &res); err != nil {
		return nil, err
	}
	if res.Code != 0 && res.Code != 200 {
		return nil, fmt.Errorf("歌手搜索失败 code=%d", res.Code)
	}
	out := &artistSearchOut{Total: res.Result.ArtistCount, Artists: make([]artistSearchItem, 0, len(res.Result.Artists))}
	for _, a := range res.Result.Artists {
		out.Artists = append(out.Artists, artistSearchItem{
			ID:        a.ID,
			Name:      a.Name,
			Alias:     a.Alias,
			Avatar:    wyResize(a.PicURL, "1500y1500"),
			AlbumSize: a.AlbumSize,
			MusicSize: a.MusicSize,
			Brief:     a.BriefDesc,
		})
	}
	out.HasMore = offset+len(out.Artists) < out.Total
	return out, nil
}

// ---------------------------------------------------------------------------
// 主页 / 详情
// ---------------------------------------------------------------------------

func (rt *router) artistHeadInfo(r *http.Request, id int64) (*artistProfile, error) {
	target := wyQuery(wyArtistHead, map[string]string{"id": strconv.FormatInt(id, 10)})
	var res struct {
		Code int `json:"code"`
		Data struct {
			VideoCount int `json:"videoCount"`
			Identify   struct {
				ActionURL string `json:"actionUrl"`
			} `json:"identify"`
			Artist struct {
				ID         int64       `json:"id"`
				Name       string      `json:"name"`
				Avatar     string      `json:"avatar"`
				Cover      string      `json:"cover"`
				Alias      []string    `json:"alias"`
				Identities []string    `json:"identities"`
				BriefDesc  string      `json:"briefDesc"`
				MusicSize  int         `json:"musicSize"`
				AlbumSize  int         `json:"albumSize"`
				MVSize     int         `json:"mvSize"`
				Rank       *artistRank `json:"rank"`
			} `json:"artist"`
		} `json:"data"`
	}
	if err := rt.wyArtistGET(r, target, &res); err != nil {
		return nil, err
	}
	if res.Code != 0 && res.Code != 200 {
		return nil, fmt.Errorf("歌手头部信息失败 code=%d", res.Code)
	}
	a := res.Data.Artist
	out := &artistProfile{
		ID:         a.ID,
		Name:       a.Name,
		Alias:      a.Alias,
		Avatar:     wyResize(a.Avatar, "1500y1500"),
		Cover:      wyResize(a.Cover, "1500y1500"),
		Brief:      a.BriefDesc,
		Identities: a.Identities,
		MusicSize:  a.MusicSize,
		AlbumSize:  a.AlbumSize,
		MVSize:     a.MVSize,
		VideoCount: res.Data.VideoCount,
		Rank:       a.Rank,
		WikiURL:    res.Data.Identify.ActionURL,
	}
	if out.ID == 0 {
		out.ID = id
	}
	return out, nil
}

func (rt *router) artistFans(r *http.Request, id int64) (int64, bool, error) {
	target := wyQuery(wyArtistFollow, map[string]string{"id": strconv.FormatInt(id, 10)})
	var res struct {
		Code int `json:"code"`
		Data struct {
			IsFollow bool  `json:"isFollow"`
			FansCnt  int64 `json:"fansCnt"`
		} `json:"data"`
	}
	if err := rt.wyArtistGET(r, target, &res); err != nil {
		return 0, false, err
	}
	if res.Code != 0 && res.Code != 200 {
		return 0, false, fmt.Errorf("歌手粉丝数失败 code=%d", res.Code)
	}
	return res.Data.FansCnt, res.Data.IsFollow, nil
}

func (rt *router) artistSongCount(r *http.Request, id int64) (*artistStats, error) {
	target := wyQuery(wyArtistSongCount, map[string]string{"id": strconv.FormatInt(id, 10)})
	var res struct {
		Code int `json:"code"`
		Data struct {
			CntSong    int `json:"cntOfSong"`
			CntCompose int `json:"cntOfCompose"`
			CntLyric   int `json:"cntOfLyric"`
		} `json:"data"`
	}
	if err := rt.wyArtistGET(r, target, &res); err != nil {
		return nil, err
	}
	if res.Code != 0 && res.Code != 200 {
		return nil, fmt.Errorf("歌手作品数失败 code=%d", res.Code)
	}
	return &artistStats{CntSong: res.Data.CntSong, CntCompose: res.Data.CntCompose, CntLyric: res.Data.CntLyric}, nil
}

func (rt *router) artistDetail(r *http.Request, id int64) (*artistProfile, []artistSongItem, error) {
	target := wyArtistDetailPath + strconv.FormatInt(id, 10)
	var res struct {
		Code   int `json:"code"`
		Artist struct {
			ID        int64    `json:"id"`
			Name      string   `json:"name"`
			Alias     []string `json:"alias"`
			Trans     string   `json:"trans"`
			PicURL    string   `json:"picUrl"`
			BriefDesc string   `json:"briefDesc"`
			AlbumSize int      `json:"albumSize"`
			MusicSize int      `json:"musicSize"`
		} `json:"artist"`
		HotSongs []map[string]any `json:"hotSongs"`
	}
	if err := rt.wyArtistGET(r, target, &res); err != nil {
		return nil, nil, err
	}
	if res.Code != 0 && res.Code != 200 {
		return nil, nil, fmt.Errorf("歌手详情失败 code=%d", res.Code)
	}
	profile := &artistProfile{
		ID:        res.Artist.ID,
		Name:      res.Artist.Name,
		Alias:     res.Artist.Alias,
		Trans:     res.Artist.Trans,
		Avatar:    wyResize(res.Artist.PicURL, "1500y1500"),
		Brief:     res.Artist.BriefDesc,
		AlbumSize: res.Artist.AlbumSize,
		MusicSize: res.Artist.MusicSize,
	}
	songs := make([]artistSongItem, 0, len(res.HotSongs))
	for _, s := range res.HotSongs {
		songs = append(songs, wyArtistSong(s))
	}
	return profile, songs, nil
}

func (rt *router) artistHome(r *http.Request, id int64, albums, songs int) (*artistHomeOut, error) {
	out := &artistHomeOut{Albums: []artistAlbum{}, Songs: []artistSongItem{}}
	var (
		head      *artistProfile
		detail    *artistProfile
		hot       []artistSongItem
		albumRes  *artistAlbumsOut
		headErr   error
		detailErr error
		albumErr  error
		wg        sync.WaitGroup
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		head, headErr = rt.artistHeadInfo(r, id)
	}()
	go func() {
		defer wg.Done()
		detail, hot, detailErr = rt.artistDetail(r, id)
	}()
	go func() {
		defer wg.Done()
		albumRes, albumErr = rt.artistAlbums(r, id, albums, 0)
	}()
	wg.Wait()

	if head == nil {
		head = detail
	}
	if head == nil {
		if headErr != nil {
			return nil, headErr
		}
		if detailErr != nil {
			return nil, detailErr
		}
		if albumErr != nil {
			return nil, albumErr
		}
		return nil, fmt.Errorf("歌手不存在")
	}
	out.Artist = *head
	if out.Artist.Brief == "" && detail != nil {
		out.Artist.Brief = detail.Brief
	}
	if out.Artist.Avatar == "" && detail != nil {
		out.Artist.Avatar = detail.Avatar
	}

	// 粉丝数与作品统计是增强项，失败不影响主页。
	var fans int64
	var follow bool
	var stats *artistStats
	var fwg sync.WaitGroup
	fwg.Add(2)
	go func() {
		defer fwg.Done()
		fans, follow, _ = rt.artistFans(r, id)
	}()
	go func() {
		defer fwg.Done()
		stats, _ = rt.artistSongCount(r, id)
	}()
	fwg.Wait()
	out.Artist.FansCount = fans
	out.Artist.IsFollow = follow
	out.Artist.Stats = stats

	if albumRes != nil {
		out.Albums = albumRes.Albums
		out.HasMore = albumRes.HasMore
		if albumRes.Total > 0 {
			out.Artist.AlbumSize = albumRes.Total
		}
	}
	if len(hot) > songs {
		hot = hot[:songs]
	}
	// 详情页失败时兜底走歌曲列表，避免主页只剩头部和专辑。
	if len(hot) == 0 {
		if list, err := rt.artistSongs(r, id, songs, 0); err == nil {
			hot = list.Songs
		}
	}
	out.Songs = hot
	if out.Artist.Name == "" && detail != nil {
		out.Artist.Name = detail.Name
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// 专辑 / 歌曲
// ---------------------------------------------------------------------------

func (rt *router) artistAlbums(r *http.Request, id int64, limit, offset int) (*artistAlbumsOut, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	target := wyArtistAlbumsPath + strconv.FormatInt(id, 10) +
		"?limit=" + strconv.Itoa(limit) + "&offset=" + strconv.Itoa(offset)
	var res struct {
		Code   int  `json:"code"`
		More   bool `json:"more"`
		Artist struct {
			AlbumSize int `json:"albumSize"`
		} `json:"artist"`
		HotAlbums []struct {
			ID          int64    `json:"id"`
			Name        string   `json:"name"`
			Alias       []string `json:"alias"`
			PicURL      string   `json:"picUrl"`
			PublishTime int64    `json:"publishTime"`
			Company     string   `json:"company"`
			Size        int      `json:"size"`
			Type        string   `json:"type"`
			SubType     string   `json:"subType"`
			Artists     []struct {
				Name string `json:"name"`
			} `json:"artists"`
		} `json:"hotAlbums"`
	}
	if err := rt.wyArtistGET(r, target, &res); err != nil {
		return nil, err
	}
	if res.Code != 0 && res.Code != 200 {
		return nil, fmt.Errorf("歌手专辑失败 code=%d", res.Code)
	}
	out := &artistAlbumsOut{ArtistID: id, Total: res.Artist.AlbumSize, HasMore: res.More, Albums: make([]artistAlbum, 0, len(res.HotAlbums))}
	if out.Total == 0 {
		out.Total = len(res.HotAlbums)
	}
	for _, a := range res.HotAlbums {
		names := make([]string, 0, len(a.Artists))
		for _, ar := range a.Artists {
			if strings.TrimSpace(ar.Name) != "" {
				names = append(names, ar.Name)
			}
		}
		out.Albums = append(out.Albums, artistAlbum{
			ID:          a.ID,
			Name:        a.Name,
			Alias:       a.Alias,
			Cover:       wyResize(a.PicURL, "1500y1500"),
			PublishDate: wyDate(a.PublishTime),
			Company:     a.Company,
			Size:        a.Size,
			Type:        a.Type,
			SubType:     a.SubType,
			Artists:     names,
		})
	}
	return out, nil
}

func wyDate(ms int64) string {
	if ms <= 0 {
		return ""
	}
	// 网易云 publishTime 是毫秒时间戳，按北京时间取日期。
	return time.UnixMilli(ms).In(time.FixedZone("CST", 8*3600)).Format("2006-01-02")
}

func (rt *router) artistSongs(r *http.Request, id int64, limit, offset int) (*artistSongsOut, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	body, err := rt.webPost(r, wyArtistSongsPath, obj().
		add("id", id).
		add("limit", limit).
		add("offset", offset).
		add("order", "hot"))
	if err != nil {
		return nil, err
	}
	var res struct {
		Code  int              `json:"code"`
		More  bool             `json:"more"`
		Songs []map[string]any `json:"songs"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("歌手歌曲返回无法解析: %w", err)
	}
	if res.Code != 0 && res.Code != 200 {
		return nil, fmt.Errorf("歌手歌曲失败 code=%d", res.Code)
	}
	ids := make([]string, 0, len(res.Songs))
	for _, s := range res.Songs {
		if id := sget(s, "id"); id != "" {
			ids = append(ids, id)
		}
	}
	details := rt.artistSongDetails(r, ids)
	out := &artistSongsOut{ArtistID: id, Total: len(res.Songs), HasMore: res.More || len(res.Songs) >= limit, Songs: make([]artistSongItem, 0, len(res.Songs))}
	for _, s := range res.Songs {
		if d := details[sget(s, "id")]; d != nil {
			s = d
		}
		out.Songs = append(out.Songs, wyArtistSong(s))
	}
	return out, nil
}

// artistSongDetails 用 /api/v3/song/detail 批量补 h/sq/l/hr 等音质字段。
// 歌手歌曲接口本身只回基础字段，不补的话列表里 size/bitrate 全是 0。
func (rt *router) artistSongDetails(r *http.Request, ids []string) map[string]map[string]any {
	out := map[string]map[string]any{}
	if len(ids) == 0 {
		return out
	}
	chunk := make(pjArr, 0, len(ids))
	for _, id := range ids {
		chunk = append(chunk, obj().add("id", phpAtoi(id)))
	}
	cJSON, _ := encodePHP(chunk, false, true)
	body, err := newClient(r.Context(), rt.d, rt.loginCookie(r)).
		simplePost(neBase+"/api/v3/song/detail", "c="+url.QueryEscape(cJSON))
	if err != nil {
		return out
	}
	j, ok := decodeJSONObject(body)
	if !ok {
		return out
	}
	for _, it := range lget(j, "songs") {
		if m, ok := it.(map[string]any); ok {
			if id := sget(m, "id"); id != "" {
				out[id] = m
			}
		}
	}
	return out
}

// wyArtistSong 把网易云歌曲对象（详情 hotSongs 或 weapi songs[]）转成统一结构。
func wyArtistSong(s map[string]any) artistSongItem {
	id := sget(s, "id")
	if id == "" {
		id = strVal(s["id"])
	}
	name := sget(s, "name")
	al := mget(s, "al")
	if al == nil {
		al = mget(s, "album")
	}
	albumName := sget(al, "name")
	albumPic := sget(al, "picUrl")
	if albumPic == "" {
		albumPic = sget(al, "blurPicUrl")
	}
	ar := lget(s, "ar")
	if len(ar) == 0 {
		ar = lget(s, "artists")
	}
	names := make([]string, 0, len(ar))
	for _, it := range ar {
		if m, ok := it.(map[string]any); ok {
			if n := sget(m, "name"); n != "" {
				names = append(names, n)
			}
		}
	}
	duration := iget(s, "dt")
	if duration == 0 {
		duration = iget(s, "duration")
	}
	size, bitrate, qualities := wyBestQuality(s)
	out := trackOut{
		ID:       id,
		Name:     name,
		Artist:   strings.Join(names, "、"),
		Album:    albumName,
		Duration: duration / 1000,
		Size:     size,
		Bitrate:  bitrate,
		Cover:    wyHDImage(albumPic),
		Link:     "https://music.163.com/song?id=" + id,
		Source:   "netease",
	}
	hasMV := iget(s, "mv") > 0
	isVIP := iget(s, "fee") == 1 || iget(s, "fee") == 4
	return artistSongItem{trackOut: out, Qualities: qualities, HasMV: hasMV, IsVIP: isVIP}
}

func wyBestQuality(s map[string]any) (int64, int64, []string) {
	type q struct {
		key  string
		name string
	}
	all := []q{{"hr", "hires"}, {"sq", "flac"}, {"h", "320"}, {"l", "128"}}
	var size, br int64
	qualities := make([]string, 0, 4)
	for _, x := range all {
		m := mget(s, x.key)
		if m == nil {
			continue
		}
		sz := iget(m, "size")
		if sz <= 0 {
			continue
		}
		qualities = append(qualities, x.name)
		if size == 0 {
			size = sz
			br = iget(m, "br") / 1000
		}
	}
	return size, br, qualities
}

// ---------------------------------------------------------------------------
// Handlers
// ---------------------------------------------------------------------------

func (rt *router) artistSearchHandler(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	if !rt.guard(w, r, "wy") {
		return
	}
	q := strings.TrimSpace(httpx.Q(r, "q"))
	if q == "" {
		httpx.Fail(w, http.StatusBadRequest, "缺少搜索关键词 q")
		return
	}
	limit := httpx.Clamp(httpx.Int(r, "limit", 30), 1, 100)
	offset := httpx.Int(r, "offset", 0)
	if offset < 0 {
		offset = 0
	}
	credential := rt.loginCookie(r)
	rt.serveCachedJSON(w, r, "singer/search", credential, func(w http.ResponseWriter, r *http.Request) {
		out, err := rt.searchArtists(r, q, limit, offset)
		if err != nil {
			httpx.Fail(w, http.StatusBadGateway, err.Error())
			return
		}
		httpx.OK0(w, out)
	})
}

func (rt *router) artistHomeHandler(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	if !rt.guard(w, r, "wy") {
		return
	}
	id, ok := artistID(w, r)
	if !ok {
		return
	}
	albums := httpx.Clamp(httpx.Int(r, "albums", 20), 1, 100)
	songs := httpx.Clamp(httpx.Int(r, "songs", 30), 1, 100)
	credential := rt.loginCookie(r)
	rt.serveCachedJSON(w, r, "singer/home", credential, func(w http.ResponseWriter, r *http.Request) {
		out, err := rt.artistHome(r, id, albums, songs)
		if err != nil {
			httpx.Fail(w, http.StatusBadGateway, err.Error())
			return
		}
		httpx.OK0(w, out)
	})
}

func (rt *router) artistAvatarHandler(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	if !rt.guard(w, r, "wy") {
		return
	}
	id, ok := artistID(w, r)
	if !ok {
		return
	}
	size := wyArtistPicSize(httpx.QDefault(r, "size", "1500y1500"))
	credential := rt.loginCookie(r)
	rt.serveCachedJSON(w, r, "singer/avatar", credential, func(w http.ResponseWriter, r *http.Request) {
		head, err := rt.artistHeadInfo(r, id)
		if err != nil {
			httpx.Fail(w, http.StatusBadGateway, err.Error())
			return
		}
		httpx.OK0(w, map[string]any{"id": id, "size": size, "avatar": wyResize(head.Avatar, size)})
	})
}

func (rt *router) artistAlbumsHandler(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	if !rt.guard(w, r, "wy") {
		return
	}
	id, ok := artistID(w, r)
	if !ok {
		return
	}
	limit := httpx.Clamp(httpx.Int(r, "limit", 20), 1, 100)
	offset := httpx.Int(r, "offset", 0)
	credential := rt.loginCookie(r)
	rt.serveCachedJSON(w, r, "singer/albums", credential, func(w http.ResponseWriter, r *http.Request) {
		out, err := rt.artistAlbums(r, id, limit, offset)
		if err != nil {
			httpx.Fail(w, http.StatusBadGateway, err.Error())
			return
		}
		httpx.OK0(w, out)
	})
}

func (rt *router) artistSongsHandler(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	if !rt.guard(w, r, "wy") {
		return
	}
	id, ok := artistID(w, r)
	if !ok {
		return
	}
	limit := httpx.Clamp(httpx.Int(r, "limit", 50), 1, 100)
	offset := httpx.Int(r, "offset", 0)
	credential := rt.loginCookie(r)
	rt.serveCachedJSON(w, r, "singer/songs", credential, func(w http.ResponseWriter, r *http.Request) {
		out, err := rt.artistSongs(r, id, limit, offset)
		if err != nil {
			httpx.Fail(w, http.StatusBadGateway, err.Error())
			return
		}
		httpx.OK0(w, out)
	})
}

func (rt *router) artistDetailHandler(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	if !rt.guard(w, r, "wy") {
		return
	}
	id, ok := artistID(w, r)
	if !ok {
		return
	}
	credential := rt.loginCookie(r)
	rt.serveCachedJSON(w, r, "singer/detail", credential, func(w http.ResponseWriter, r *http.Request) {
		profile, hot, err := rt.artistDetail(r, id)
		if err != nil {
			httpx.Fail(w, http.StatusBadGateway, err.Error())
			return
		}
		httpx.OK0(w, artistDetailOut{Artist: *profile, Songs: hot})
	})
}
