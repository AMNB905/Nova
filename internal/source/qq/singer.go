package qq

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"

	"ammusic/internal/httpx"
)

// 歌手模块来自 C:\逆向\QQ音乐歌手接口逆向报告.md。
//
// 可用通道：
//   - 歌手搜索 music.musichallSinger.SingerList / GetSingerList
//   - 歌手专辑 music.musichallAlbum.AlbumListServer / GetAlbumList
//   - 歌手歌曲 music.musichallSong.SongListInter / GetSingerSongList
//   - 歌手详情 c.y.qq.com/v8/fcg-bin/fcg_v8_singer_detail_cp.fcg
//
// 头像不在接口里返回（singer_pic 恒为空），按 CDN 规则拼
// https://y.qq.com/music/photo_new/T001R{size}x{size}M000{mid}.jpg。
// SingerInfoServer 走 JCE、UnifiedHomepage 需要 encryptUin，都不在 JSON 通道内。

var singerPicSizes = []int{150, 300, 500}

func singerPicSize(size int) int {
	switch {
	case size <= 0:
		return 300
	case size < 225:
		return 150
	case size < 400:
		return 300
	default:
		return 500
	}
}

// singerPic 把任意尺寸归一到 CDN 实际提供的 150/300/500 三档。
func singerPic(mid string, size int) string {
	size = singerPicSize(size)
	return fmt.Sprintf("https://y.qq.com/music/photo_new/T001R%dx%dM000%s.jpg", size, size, mid)
}

func albumCover(albumMid string) string {
	if albumMid == "" {
		return ""
	}
	return fmt.Sprintf("https://y.qq.com/music/photo_new/T002R300x300M000%s.jpg", albumMid)
}

type singerProfile struct {
	SingerID   int64  `json:"singer_id"`
	SingerMid  string `json:"singer_mid"`
	SingerPMid string `json:"singer_pmid,omitempty"`
	Name       string `json:"name"`
	OtherName  string `json:"other_name,omitempty"`
	Spell      string `json:"spell,omitempty"`
	ConcernNum int64  `json:"concern_num"`
	AreaID     int64  `json:"area_id"`
	CountryID  int64  `json:"country_id,omitempty"`
	Country    string `json:"country,omitempty"`
	Trend      int64  `json:"trend,omitempty"`
	PicURL     string `json:"pic_url"`
}

type singerSearchResult struct {
	Total   int             `json:"total"`
	HasMore bool            `json:"has_more"`
	Singers []singerProfile `json:"singers"`
}

type singerAlbum struct {
	AlbumID       int64  `json:"album_id"`
	AlbumMid      string `json:"album_mid"`
	AlbumName     string `json:"album_name"`
	AlbumTranName string `json:"album_tran_name,omitempty"`
	PublishDate   string `json:"publish_date,omitempty"`
	AlbumType     string `json:"album_type,omitempty"`
	TotalNum      int64  `json:"total_num,omitempty"`
	PicURL        string `json:"pic_url"`
}

type singerAlbumResult struct {
	SingerMid string        `json:"singer_mid"`
	Total     int           `json:"total"`
	Albums    []singerAlbum `json:"albums"`
}

type singerSongItem struct {
	Song
	Qualities []string `json:"qualities"`
	HasMV     bool     `json:"has_mv"`
}

type singerSongResult struct {
	SingerMid string           `json:"singer_mid"`
	Total     int              `json:"total"`
	Songs     []singerSongItem `json:"songs"`
}

type singerHomepage struct {
	Singer     singerProfile    `json:"singer"`
	Avatar     string           `json:"avatar"`
	AvatarBig  string           `json:"avatar_big"`
	Brief      string           `json:"brief,omitempty"`
	AlbumTotal int              `json:"album_total"`
	SongTotal  int              `json:"song_total"`
	MVTotal    int              `json:"mv_total"`
	Albums     []singerAlbum    `json:"albums"`
	Songs      []singerSongItem `json:"songs"`
}

// singerCall 复用 App 版 musicu 通道（ct=24 / authst=qm_keyst），返回 req_0.data。
func (s *server) singerCall(ctx context.Context, cookieStr, module, method string, param map[string]any) (*OObj, error) {
	raw, err := s.discoverCall(ctx, cookieStr, module, method, param)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return newOObj(), nil
	}
	v, err := parseJSON(raw)
	if err != nil {
		return nil, fmt.Errorf("qq 歌手接口返回无法解析: %w", err)
	}
	o := jobj(v)
	if o == nil {
		return newOObj(), nil
	}
	return o, nil
}

// SearchSingers 歌手搜索。page 从 0 开始。
func (s *server) searchSingers(ctx context.Context, cookieStr, query string, page, num int) (*singerSearchResult, error) {
	if strings.TrimSpace(query) == "" {
		return nil, errParse("缺少搜索关键词 q")
	}
	if num <= 0 {
		num = 10
	}
	if num > 50 {
		num = 50
	}
	if page < 0 {
		page = 0
	}
	data, err := s.singerCall(ctx, cookieStr,
		"music.musichallSinger.SingerList", "GetSingerList",
		map[string]any{"Page": 0, "Num": 200, "Query": query, "area": 0, "sex": 0, "genre": 0})
	if err != nil {
		return nil, err
	}
	out := &singerSearchResult{Singers: []singerProfile{}}
	hotlist := jarr(data.get("hotlist"))
	// 上游对 Query 搜索基本忽略 Page/Num（实测 num=3 仍回 200 条），
	// 所以固定拉一页完整的 200 条，再在本地切片，分页才真的有效。
	start := page * num
	if start < 0 {
		start = 0
	}
	if start > len(hotlist) {
		start = len(hotlist)
	}
	end := start + num
	if end > len(hotlist) {
		end = len(hotlist)
	}
	out.HasMore = end < len(hotlist)
	for _, iv := range hotlist[start:end] {
		it := jobj(iv)
		if it == nil {
			continue
		}
		mid := jstr(it.get("singer_mid"))
		if mid == "" {
			continue
		}
		name := jstr(it.get("singer_name"))
		out.Singers = append(out.Singers, singerProfile{
			SingerID:   jint(it.get("singer_id")),
			SingerMid:  mid,
			SingerPMid: jstr(it.get("singer_pmid")),
			Name:       name,
			OtherName:  jstr(it.get("other_name")),
			Spell:      jstr(it.get("spell")),
			ConcernNum: jint(it.get("concernNum")),
			AreaID:     jint(it.get("area_id")),
			CountryID:  jint(it.get("country_id")),
			Country:    jstr(it.get("country")),
			Trend:      jint(it.get("trend")),
			PicURL:     singerPic(mid, 300),
		})
		if len(out.Singers) >= num {
			break
		}
	}
	out.Total = len(out.Singers)
	return out, nil
}

// SingerAlbums 歌手专辑列表。page 从 0 开始，order=1 按发布时间倒序。
func (s *server) singerAlbums(ctx context.Context, cookieStr, singerMid string, page, num int) (*singerAlbumResult, error) {
	if strings.TrimSpace(singerMid) == "" {
		return nil, errParse("缺少 singer_mid")
	}
	if num <= 0 {
		num = 20
	}
	if num > 50 {
		num = 50
	}
	if page < 0 {
		page = 0
	}
	data, err := s.singerCall(ctx, cookieStr,
		"music.musichallAlbum.AlbumListServer", "GetAlbumList",
		map[string]any{"singerMid": singerMid, "page": page, "num": num, "order": 1})
	if err != nil {
		return nil, err
	}
	out := &singerAlbumResult{SingerMid: singerMid, Total: int(jint(data.get("total"))), Albums: []singerAlbum{}}
	for _, iv := range jarr(data.get("albumList")) {
		it := jobj(iv)
		if it == nil {
			continue
		}
		mid := jstr(it.get("albumMid"))
		out.Albums = append(out.Albums, singerAlbum{
			AlbumID:       jint(it.get("albumID")),
			AlbumMid:      mid,
			AlbumName:     jstr(it.get("albumName")),
			AlbumTranName: jstr(it.get("albumTranName")),
			PublishDate:   jstr(it.get("publishDate")),
			AlbumType:     jstr(it.get("albumType")),
			TotalNum:      jint(it.get("totalNum")),
			PicURL:        albumCover(mid),
		})
	}
	if out.Total == 0 {
		out.Total = len(out.Albums)
	}
	return out, nil
}

type singerTrack struct {
	ID       int64            `json:"id"`
	Mid      string           `json:"mid"`
	Name     string           `json:"name"`
	Title    string           `json:"title"`
	Interval int              `json:"interval"`
	Singer   []discoverSinger `json:"singer"`
	Album    discoverAlbum    `json:"album"`
	File     discoverFile     `json:"file"`
	MV       struct {
		ID  int64  `json:"id"`
		Vid string `json:"vid"`
	} `json:"mv"`
}

// detailTrack 是网页端歌手详情 getSongInfo[] 的字段（下划线/缩写混排）。
type detailTrack struct {
	ID        int64            `json:"songid"`
	Mid       string           `json:"songmid"`
	Name      string           `json:"songname"`
	AlbumMid  string           `json:"albummid"`
	AlbumName string           `json:"albumname"`
	Interval  int              `json:"interval"`
	Size128   int64            `json:"size128"`
	Size320   int64            `json:"size320"`
	SizeFLAC  int64            `json:"sizeflac"`
	SizeHires int64            `json:"sizehires"`
	Singer    []discoverSinger `json:"singer"`
	Vid       string           `json:"vid"`
}

func (t detailTrack) song(fallbackSinger string) singerSongItem {
	names := make([]string, 0, len(t.Singer))
	for _, x := range t.Singer {
		if strings.TrimSpace(x.Name) != "" {
			names = append(names, x.Name)
		}
	}
	artist := strings.Join(names, "、")
	if artist == "" {
		artist = fallbackSinger
	}
	size, bitrate := pickQuality(t.SizeFLAC, t.Size320, t.Size128, int64(t.Interval))
	song := newSong()
	song.ID = t.Mid
	song.Name = t.Name
	song.Artist = artist
	song.Album = t.AlbumName
	song.AlbumID = t.AlbumMid
	song.Duration = t.Interval
	song.Size = size
	song.Bitrate = bitrate
	song.Cover = songCover(t.AlbumMid)
	song.CoverSmall = smallCover(song.Cover)
	song.Link = "https://y.qq.com/n/ryqq/songDetail/" + t.Mid
	song.Extra.o.set("songmid", t.Mid)
	song.Extra.o.set("song_id", itoa64(t.ID))

	var qs []string
	if t.Size128 > 0 {
		qs = append(qs, "128")
	}
	if t.Size320 > 0 {
		qs = append(qs, "320")
	}
	if t.SizeFLAC > 0 {
		qs = append(qs, "flac")
	}
	if t.SizeHires > 0 {
		qs = append(qs, "hires")
	}
	return singerSongItem{Song: song, Qualities: qs, HasMV: t.Vid != ""}
}

func (t singerTrack) song(fallbackSinger string) singerSongItem {
	mid := strings.TrimSpace(t.Mid)
	name := strings.TrimSpace(t.Name)
	if name == "" {
		name = strings.TrimSpace(t.Title)
	}
	names := make([]string, 0, len(t.Singer))
	for _, x := range t.Singer {
		if strings.TrimSpace(x.Name) != "" {
			names = append(names, x.Name)
		}
	}
	artist := strings.Join(names, "、")
	if artist == "" {
		artist = fallbackSinger
	}
	size, bitrate := pickQuality(t.File.SizeFLAC, t.File.Size320, t.File.Size128, int64(t.Interval))
	song := newSong()
	song.ID = mid
	song.Name = name
	song.Artist = artist
	song.Album = t.Album.Name
	song.AlbumID = t.Album.Mid
	song.Duration = t.Interval
	song.Size = size
	song.Bitrate = bitrate
	song.Cover = songCover(t.Album.Mid)
	song.CoverSmall = smallCover(song.Cover)
	song.Link = "https://y.qq.com/n/ryqq/songDetail/" + mid
	song.Extra.o.set("songmid", mid)
	song.Extra.o.set("song_id", itoa64(t.ID))

	var qs []string
	if t.File.Size128 > 0 {
		qs = append(qs, "128")
	}
	if t.File.Size320 > 0 {
		qs = append(qs, "320")
	}
	if t.File.SizeFLAC > 0 {
		qs = append(qs, "flac")
	}
	if t.File.SizeHires > 0 {
		qs = append(qs, "hires")
	}
	return singerSongItem{Song: song, Qualities: qs, HasMV: t.MV.Vid != ""}
}

// SingerSongs 歌手歌曲列表。page 从 0 开始；fallbackSinger 用于上游不返回
// singer[] 时补齐歌手名（歌主页会传入当前歌手名）。
func (s *server) singerSongs(ctx context.Context, cookieStr, singerMid, fallbackSinger string, page, num int) (*singerSongResult, error) {
	if strings.TrimSpace(singerMid) == "" {
		return nil, errParse("缺少 singer_mid")
	}
	if num <= 0 {
		num = 30
	}
	if num > 50 {
		num = 50
	}
	if page < 0 {
		page = 0
	}
	data, err := s.singerCall(ctx, cookieStr,
		"music.musichallSong.SongListInter", "GetSingerSongList",
		map[string]any{"singerMid": singerMid, "page": page, "num": num})
	if err != nil {
		return nil, err
	}
	out := &singerSongResult{SingerMid: singerMid, Total: int(jint(data.get("totalNum"))), Songs: []singerSongItem{}}
	for _, iv := range jarr(data.get("songList")) {
		it := jobj(iv)
		if it == nil {
			continue
		}
		info := jobj(it.get("songInfo"))
		if info == nil {
			info = it
		}
		var tr singerTrack
		if raw, err := json.Marshal(info); err == nil {
			_ = json.Unmarshal(raw, &tr)
		}
		if strings.TrimSpace(tr.Mid) == "" {
			continue
		}
		out.Songs = append(out.Songs, tr.song(fallbackSinger))
	}
	if out.Total == 0 {
		out.Total = len(out.Songs)
	}
	return out, nil
}

func singerDetailEndpoint() string {
	if v := strings.TrimSpace(os.Getenv("QQ_SINGER_DETAIL_ENDPOINT")); v != "" {
		return v
	}
	return "https://c.y.qq.com/v8/fcg-bin/fcg_v8_singer_detail_cp.fcg"
}

// singerDetailRaw 拉网页端歌手详情。该响应存在 Ftrack_id/ftrack_id 这类
// 仅大小写不同的重复键，标准 JSON 允许、Go 也能解析，因此直接按对象返回。
func (s *server) singerDetailRaw(ctx context.Context, cookieStr, singerMid string) (*OObj, error) {
	if strings.TrimSpace(singerMid) == "" {
		return nil, errParse("缺少 singer_mid")
	}
	target := singerDetailEndpoint() + "?singermid=" + url.QueryEscape(singerMid) + "&format=json"
	headers := map[string]string{
		"User-Agent": uaPC,
		"Referer":    "https://y.qq.com/",
	}
	setCookieHeader(headers, cookieStr)
	body, err := s.get(ctx, target, headers)
	if err != nil {
		return nil, err
	}
	v, err := parseJSON(body)
	if err != nil {
		return nil, fmt.Errorf("qq 歌手详情返回无法解析: %w", err)
	}
	o := jobj(v)
	if o == nil {
		return nil, errParse("qq 歌手详情为空")
	}
	return o, nil
}

func (s *server) singerHomepage(ctx context.Context, cookieStr, singerMid string, albums, songs int) (*singerHomepage, error) {
	out := &singerHomepage{
		Singer:    singerProfile{SingerMid: singerMid, Name: ""},
		Avatar:    singerPic(singerMid, 300),
		AvatarBig: singerPic(singerMid, 500),
		Albums:    []singerAlbum{},
		Songs:     []singerSongItem{},
	}

	var (
		detail    *OObj
		albumsRes *singerAlbumResult
		detailErr error
		albumErr  error
		songErr   error
		wg        sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		detail, detailErr = s.singerDetailRaw(ctx, cookieStr, singerMid)
	}()
	go func() {
		defer wg.Done()
		albumsRes, albumErr = s.singerAlbums(ctx, cookieStr, singerMid, 0, albums)
	}()
	wg.Wait()

	if detail != nil {
		if si := jobj(detail.get("getSingerInfo")); si != nil {
			out.Singer = singerProfile{
				SingerID:  jint(si.get("Fsinger_id")),
				SingerMid: jstr(si.get("Fsinger_mid")),
				Name:      jstr(si.get("Fsinger_name")),
				OtherName: jstr(si.get("Fother_name")),
				AreaID:    jint(si.get("Farea")),
				CountryID: jint(si.get("Fcountry")),
				PicURL:    singerPic(singerMid, 300),
			}
			if out.Singer.SingerMid == "" {
				out.Singer.SingerMid = singerMid
			}
		}
		out.Brief = strings.TrimSpace(jstr(detail.get("singerBrief")))
		out.AlbumTotal = int(jint(detail.get("total_album")))
		out.SongTotal = int(jint(detail.get("total_song")))
		out.MVTotal = int(jint(detail.get("total_mv")))

		// getSongInfo 是网页端按热度排好的 30 首，优先用它做「热门歌曲」；
		// SongListInter 是按发行时间倒序，适合完整歌曲列表，不适合主页。
		if list := jarr(detail.get("getSongInfo")); len(list) > 0 {
			limit := songs
			if limit > len(list) {
				limit = len(list)
			}
			for _, iv := range list[:limit] {
				info := jobj(iv)
				if info == nil {
					continue
				}
				var tr detailTrack
				if raw, err := json.Marshal(info); err == nil {
					_ = json.Unmarshal(raw, &tr)
				}
				if strings.TrimSpace(tr.Mid) == "" {
					continue
				}
				out.Songs = append(out.Songs, tr.song(out.Singer.Name))
			}
		}
	}

	if albumsRes != nil {
		out.Albums = albumsRes.Albums
		if albumsRes.Total > 0 {
			out.AlbumTotal = albumsRes.Total
		}
	}

	// 详情页没有热门歌曲时再退回歌曲列表接口，保证主页不会空着。
	if len(out.Songs) == 0 {
		songsRes, err := s.singerSongs(ctx, cookieStr, singerMid, out.Singer.Name, 0, songs)
		songErr = err
		if songsRes != nil {
			out.Songs = songsRes.Songs
			if songsRes.Total > 0 {
				out.SongTotal = songsRes.Total
			}
		}
	}
	if detailErr != nil && albumErr != nil && songErr != nil {
		return nil, detailErr
	}
	return out, nil
}

func (s *server) handleSingerSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(httpx.Q(r, "q"))
	if q == "" {
		httpx.Fail(w, 400, "缺少搜索关键词 q")
		return
	}
	page := httpx.Clamp(queryIntDefault(r, "page", 0), 0, 100)
	num := httpx.Clamp(queryIntDefault(r, "n", queryIntDefault(r, "num", 10)), 1, 50)
	res, err := s.searchSingers(r.Context(), s.cookieText(r.Context()), q, page, num)
	if err != nil {
		httpx.Fail(w, 502, err.Error())
		return
	}
	httpx.OK0(w, res)
}

func (s *server) handleSingerAlbums(w http.ResponseWriter, r *http.Request) {
	mid := strings.TrimSpace(httpx.Q(r, "mid"))
	if mid == "" {
		httpx.Fail(w, 400, "缺少 singer_mid")
		return
	}
	page := httpx.Clamp(queryIntDefault(r, "page", 0), 0, 100)
	num := httpx.Clamp(queryIntDefault(r, "n", queryIntDefault(r, "num", 20)), 1, 50)
	res, err := s.singerAlbums(r.Context(), s.cookieText(r.Context()), mid, page, num)
	if err != nil {
		httpx.Fail(w, 502, err.Error())
		return
	}
	httpx.OK0(w, res)
}

func (s *server) handleSingerSongs(w http.ResponseWriter, r *http.Request) {
	mid := strings.TrimSpace(httpx.Q(r, "mid"))
	if mid == "" {
		httpx.Fail(w, 400, "缺少 singer_mid")
		return
	}
	page := httpx.Clamp(queryIntDefault(r, "page", 0), 0, 100)
	num := httpx.Clamp(queryIntDefault(r, "n", queryIntDefault(r, "num", 30)), 1, 50)
	res, err := s.singerSongs(r.Context(), s.cookieText(r.Context()), mid, strings.TrimSpace(httpx.Q(r, "name")), page, num)
	if err != nil {
		httpx.Fail(w, 502, err.Error())
		return
	}
	httpx.OK0(w, res)
}

func (s *server) handleSingerHomepage(w http.ResponseWriter, r *http.Request) {
	mid := strings.TrimSpace(httpx.Q(r, "mid"))
	if mid == "" {
		httpx.Fail(w, 400, "缺少 singer_mid")
		return
	}
	albums := httpx.Clamp(queryIntDefault(r, "albums", 20), 1, 50)
	songs := httpx.Clamp(queryIntDefault(r, "songs", 30), 1, 50)
	res, err := s.singerHomepage(r.Context(), s.cookieText(r.Context()), mid, albums, songs)
	if err != nil {
		httpx.Fail(w, 502, err.Error())
		return
	}
	httpx.OK0(w, res)
}

func (s *server) handleSingerAvatar(w http.ResponseWriter, r *http.Request) {
	mid := strings.TrimSpace(httpx.Q(r, "mid"))
	if mid == "" {
		httpx.Fail(w, 400, "缺少 singer_mid")
		return
	}
	size := httpx.Clamp(queryIntDefault(r, "size", 300), 1, 2000)
	actual := singerPicSize(size)
	httpx.OK0(w, objOf(
		"mid", mid,
		"size", actual,
		"avatar", singerPic(mid, size),
		"sizes", singerPicSizes,
	))
}

func (s *server) handleSingerDetail(w http.ResponseWriter, r *http.Request) {
	mid := strings.TrimSpace(httpx.Q(r, "mid"))
	if mid == "" {
		httpx.Fail(w, 400, "缺少 singer_mid")
		return
	}
	raw, err := s.singerDetailRaw(r.Context(), s.cookieText(r.Context()), mid)
	if err != nil {
		httpx.Fail(w, 502, err.Error())
		return
	}
	httpx.OK0(w, raw)
}
