package qq

import (
	"context"
	"net/http"
	"net/url"
	"sort"

	"ammusic/internal/httpx"
)

/* ---------- mv entity shapes (field order = PHP array order) ---------- */

type mvSinger struct {
	ID   int64  `json:"id"`
	Mid  string `json:"mid"`
	Name string `json:"name"`
}

type mvListItem struct {
	Vid        string     `json:"vid"`
	Mvid       int64      `json:"mvid"`
	Title      string     `json:"title"`
	Subtitle   string     `json:"subtitle"`
	Duration   int64      `json:"duration"`
	Pic        string     `json:"pic"`
	PlayCnt    int64      `json:"playcnt"`
	Score      phpFloat   `json:"score"`
	StarCnt    int64      `json:"star_cnt"`
	CommentCnt int64      `json:"comment_cnt"`
	PubDate    int64      `json:"pubdate"`
	Singers    []mvSinger `json:"singers"`
}

type mvListResult struct {
	Total    int64        `json:"total"`
	List     []mvListItem `json:"list"`
	Area     int          `json:"area"`
	Version  int          `json:"version"`
	Page     int          `json:"page"`
	PageSize int          `json:"pageSize"`
}

type mvQuality struct {
	FileType int64  `json:"filetype"`
	Label    string `json:"label"`
	URL      string `json:"url"`
}

type mvPlayback struct {
	Vid       string      `json:"vid"`
	Playable  bool        `json:"playable"`
	Qualities []mvQuality `json:"qualities"`
	BestURL   string      `json:"best_url"`
	Expire    int64       `json:"expire"`
}

func mvFileTypeLabel(ft int64) string {
	switch ft {
	case 10:
		return "标清"
	case 20:
		return "高清"
	case 30:
		return "超清"
	case 40:
		return "蓝光"
	case 50:
		return "蓝光 4K"
	}
	return "档位" + itoa64(ft)
}

// mvCall mirrors QQMv::call: GET musicu.fcg with a urlencoded JSON data param.
func (s *server) mvCall(ctx context.Context, cookieStr string, body *OObj) (*OObj, error) {
	target := "https://u.y.qq.com/cgi-bin/musicu.fcg?data=" + url.QueryEscape(string(jsonBody(body)))
	headers := map[string]string{
		"User-Agent": profileUA,
		"Referer":    "https://y.qq.com/",
	}
	setCookieHeader(headers, cookieStr)
	raw, err := s.get(ctx, target, headers)
	if err != nil {
		return nil, err
	}
	resp, ok := decodeObj(raw)
	if !ok {
		return nil, errParse("qq mv gateway parse error")
	}
	return resp, nil
}

// mvEnsureOK mirrors QQMv::ensureOk (note: the error message keeps the empty
// msg suffix, so it ends with a space when msg is absent).
func mvEnsureOK(resp *OObj, key string) (*OObj, error) {
	sub := jobj(resp.get(key))
	if sub == nil {
		return nil, errParse("qq mv " + key + " error: code=missing ")
	}
	rawCode := sub.get("code")
	if jint(jissetDefault(rawCode, -1)) != 0 {
		return nil, errParse("qq mv " + key + " error: code=" +
			phpStrDefault(rawCode, "-1") + " " + jstr(sub.get("msg")))
	}
	return jobj(sub.get("data")), nil
}

// getMvCategories returns the {"area":[...],"version":[...]} object.
func (s *server) getMvCategories(ctx context.Context, cookieStr string) (*OObj, error) {
	resp, err := s.mvCall(ctx, cookieStr, objOf(
		"comm", objOf("ct", 24),
		"mv_tag", objOf(
			"module", "MvService.MvInfoProServer",
			"method", "GetAllocTag",
			"param", newOObj(),
		),
	))
	if err != nil {
		return nil, err
	}
	data, err := mvEnsureOK(resp, "mv_tag")
	if err != nil {
		return nil, err
	}
	area := data.get("area")
	if !jisset(area) {
		area = arrOf()
	}
	version := data.get("version")
	if !jisset(version) {
		version = arrOf()
	}
	return objOf("area", area, "version", version), nil
}

func (s *server) getMvList(ctx context.Context, cookieStr string, area, version, page, pageSize int) (mvListResult, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 1
	}
	if pageSize > 50 {
		pageSize = 50
	}
	start := (page - 1) * pageSize

	resp, err := s.mvCall(ctx, cookieStr, objOf(
		"comm", objOf("ct", 24),
		"mv_list", objOf(
			"module", "MvService.MvInfoProServer",
			"method", "GetAllocMvInfo",
			"param", objOf(
				"start", start,
				"size", pageSize,
				"version_id", version,
				"area_id", area,
				"order", 1,
			),
		),
	))
	if err != nil {
		return mvListResult{}, err
	}
	data, err := mvEnsureOK(resp, "mv_list")
	if err != nil {
		return mvListResult{}, err
	}

	list := make([]mvListItem, 0, pageSize)
	for _, iv := range jarr(data.get("list")) {
		m := jobj(iv)
		singers := make([]mvSinger, 0, 2)
		for _, sv := range jarr(m.get("singers")) {
			s := jobj(sv)
			singers = append(singers, mvSinger{
				ID:   jint(s.get("id")),
				Mid:  jstr(s.get("mid")),
				Name: jstr(s.get("name")),
			})
		}
		list = append(list, mvListItem{
			Vid:        jstr(m.get("vid")),
			Mvid:       jint(m.get("mvid")),
			Title:      jstr(m.get("title")),
			Subtitle:   jstr(m.get("subtitle")),
			Duration:   jint(m.get("duration")),
			Pic:        httpsURL(jstr(m.get("picurl"))),
			PlayCnt:    jint(m.get("playcnt")),
			Score:      phpFloat(jfloat(m.get("score"))),
			StarCnt:    jint(m.get("star_cnt")),
			CommentCnt: jint(m.get("comment_cnt")),
			PubDate:    jint(m.get("pubdate")),
			Singers:    singers,
		})
	}

	return mvListResult{
		Total:    jint(data.get("total")),
		List:     list,
		Area:     area,
		Version:  version,
		Page:     page,
		PageSize: pageSize,
	}, nil
}

func normalizeMvInfo(item *OObj) *OObj {
	singers := arrOf()
	for _, sv := range jarr(item.get("singers")) {
		s := jobj(sv)
		singers.append(objOf(
			"id", jint(s.get("id")),
			"mid", jstr(s.get("mid")),
			"name", jstr(s.get("name")),
		))
	}
	return objOf(
		"vid", jstr(item.get("vid")),
		"name", jstr(item.get("name")),
		"desc", jstr(item.get("desc")),
		"duration", jint(item.get("duration")),
		"cover", httpsURL(jstr(item.get("cover_pic"))),
		"playcnt", jint(item.get("playcnt")),
		"pubdate", jint(item.get("pubdate")),
		"isfav", jint(item.get("isfav")),
		"singers", singers,
	)
}

// getMvInfo mirrors QQMv::getMvInfo for a single vid: a single result is
// returned as the info object, an empty result as [] (PHP array).
func (s *server) getMvInfo(ctx context.Context, cookieStr, vid string) (any, error) {
	vidList := arrOf(vid)
	resp, err := s.mvCall(ctx, cookieStr, objOf(
		"comm", objOf("ct", 24),
		"mvinfo", objOf(
			"module", "video.VideoDataServer",
			"method", "get_video_info_batch",
			"param", objOf(
				"vidlist", vidList,
				"required", arrOf(
					"vid", "type", "sid", "cover_pic", "duration", "singers",
					"video_switch", "msg", "name", "desc", "playcnt", "pubdate",
					"isfav", "gmid",
				),
			),
		),
	))
	if err != nil {
		return nil, err
	}
	data, err := mvEnsureOK(resp, "mvinfo")
	if err != nil {
		return nil, err
	}
	infos := make([]*OObj, 0, 1)
	for _, k := range data.keys {
		if item := jobj(data.vals[k]); item != nil {
			infos = append(infos, normalizeMvInfo(item))
		}
	}
	if len(infos) > 0 {
		return infos[0], nil
	}
	return arrOf(), nil
}

func (s *server) getMvURL(ctx context.Context, cookieStr, vid string) (mvPlayback, error) {
	resp, err := s.mvCall(ctx, cookieStr, objOf(
		"comm", objOf("ct", 24),
		"getMvUrl", objOf(
			"module", "gosrf.Stream.MvUrlProxy",
			"method", "GetMvUrls",
			"param", objOf(
				"vids", arrOf(vid),
				"request_typet", 10001,
			),
		),
	))
	if err != nil {
		return mvPlayback{}, err
	}
	data, err := mvEnsureOK(resp, "getMvUrl")
	if err != nil {
		return mvPlayback{}, err
	}

	expire := int64(0)
	qualities := make([]mvQuality, 0, 4)
	if node := jobj(data.get(vid)); node != nil {
		for _, qv := range jarr(node.get("mp4")) {
			q := jobj(qv)
			u := ""
			if ff := jarr(q.get("freeflow_url")); len(ff) > 0 {
				u = jstr(ff[0])
			} else if us := jarr(q.get("url")); len(us) > 0 {
				u = jstr(us[0])
			} else if cs := jarr(q.get("comm_url")); len(cs) > 0 {
				u = jstr(cs[0])
			}
			if u == "" {
				continue
			}
			if expire == 0 {
				expire = jint(q.get("expire"))
			}
			ft := jint(q.get("filetype"))
			qualities = append(qualities, mvQuality{
				FileType: ft,
				Label:    mvFileTypeLabel(ft),
				URL:      httpsURL(u),
			})
		}
	}
	sort.SliceStable(qualities, func(i, j int) bool {
		return qualities[i].FileType > qualities[j].FileType
	})

	best := ""
	if len(qualities) > 0 {
		best = qualities[0].URL
	}
	return mvPlayback{
		Vid:       vid,
		Playable:  len(qualities) > 0,
		Qualities: qualities,
		BestURL:   best,
		Expire:    expire,
	}, nil
}

/* ---------- handlers ---------- */

func (s *server) handleMvSong(w http.ResponseWriter, r *http.Request) {
	var songMid string
	if queryHas(r, "songmid") {
		songMid = httpx.Q(r, "songmid")
	} else {
		songMid = httpx.Q(r, "mid")
	}
	if songMid == "" {
		httpx.Fail(w, 400, "缺少 songmid")
		return
	}
	cookieStr := s.cookieText(r.Context())
	song, err := s.fetchSongDetail(r.Context(), cookieStr, songMid)
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	mvVid := jtrim(song.extraVal("mv_vid"))
	if mvVid == "" {
		httpx.OK0(w, objOf("has_mv", false, "song", song))
		return
	}
	info, err := s.getMvInfo(r.Context(), cookieStr, mvVid)
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	playback, err := s.getMvURL(r.Context(), cookieStr, mvVid)
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	httpx.OK0(w, objOf(
		"has_mv", true,
		"song", song,
		"mv", info,
		"playback", playback,
	))
}

func (s *server) handleMvCategories(w http.ResponseWriter, r *http.Request) {
	data, err := s.getMvCategories(r.Context(), s.cookieText(r.Context()))
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	httpx.OK0(w, data)
}

func (s *server) handleMvList(w http.ResponseWriter, r *http.Request) {
	data, err := s.getMvList(r.Context(), s.cookieText(r.Context()),
		queryIntDefault(r, "area", 15),
		queryIntDefault(r, "version", 7),
		queryIntDefault(r, "page", 1),
		queryIntDefault(r, "pageSize", 20))
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	httpx.OK0(w, data)
}

func (s *server) handleMvInfo(w http.ResponseWriter, r *http.Request) {
	vid := httpx.Q(r, "vid")
	if vid == "" {
		httpx.Fail(w, 400, "缺少 vid")
		return
	}
	data, err := s.getMvInfo(r.Context(), s.cookieText(r.Context()), vid)
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	httpx.OK0(w, data)
}
