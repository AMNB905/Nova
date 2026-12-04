package qq

import (
	"context"
	"net/http"
	"strings"
	"time"

	"ammusic/internal/httpx"
)

const (
	dailyDirDaily   = 202
	dailyDirNewSong = 203
	dailyCV         = 20080008
	dailyCT         = 11
)

// dailyRecommend mirrors QQDaily::dailyRecommend. It returns the msg/data pair
// plus the PHP result code (only -4 must turn into HTTP 502 at the route).
func (s *server) dailyRecommend(ctx context.Context, cookieStr string, dirid int, uin string) (string, any, int) {
	cookie := cookieStr

	loginUin := extractRecognizeUin(cookie)
	if uin == "" {
		uin = loginUin
	}
	if uin == "" || uin == "0" {
		uin = extractRecognizeUin(cookie)
	}

	payload := jsonBody(objOf(
		"comm", objOf(
			"ct", dailyCT,
			"cv", dailyCV,
			"v", dailyCV,
			"uin", uin,
			"format", "json",
			"platform", "wk",
			"needNewCode", 0,
		),
		"req_0", objOf(
			"module", "music.srfDissInfo.aiDissInfo",
			"method", "get_aiDissinfo",
			"param", objOf(
				"new_format", 1,
				"disstid", 0,
				"enc_host_uin", uin,
				"dirid", dirid,
				"onlysonglist", 0,
				"need_game_ad", 1,
				"optype", 0,
				"orderlist", 1,
				"tag", 1,
				"userinfo", 1,
				"is_mobile", 1,
				"censor_status", 1,
				"local_time", time.Now().Unix(),
				"update_rtime", 0,
				"ctx", 0,
			),
		),
	))

	headers := map[string]string{
		"User-Agent":   "QQMusic 20080008(android 11)",
		"Content-Type": "application/json; charset=utf-8",
	}
	if cookie != "" {
		headers["Cookie"] = cookie
	}

	json, ok := s.dailyPost(ctx, "https://u.y.qq.com/cgi-bin/musicu.fcg", payload, headers)
	if !ok {
		json, ok = s.dailyPost(ctx, "https://u6.y.qq.com/cgi-bin/musicu.fcg", payload, headers)
	}
	if !ok {
		return "请求失败或响应非 JSON", nil, -4
	}
	return normalizeDaily(json, dirid, uin)
}

func (s *server) dailyPost(ctx context.Context, target string, payload []byte, headers map[string]string) (*OObj, bool) {
	body, err := s.post(ctx, target, payload, headers)
	if err != nil {
		return nil, false
	}
	return decodeObj(body)
}

func normalizeDaily(json *OObj, dirid int, uin string) (string, any, int) {
	req0 := jobj(json.get("req_0"))
	data := jobj(req0.get("data"))
	di := jobj(data.get("dirinfo"))

	songs := arrOf()
	for _, sv := range anyList(data.get("songlist")) {
		s := jobj(sv)
		singers := arrOf()
		names := make([]string, 0, 2)
		for _, gv := range anyList(s.get("singer")) {
			sg := jobj(gv)
			singers.append(objOf(
				"id", sg.get("id"),
				"mid", sg.get("mid"),
				"name", sg.get("name"),
			))
			names = append(names, jstr(sg.get("name")))
		}
		album := jobj(s.get("album"))
		songs.append(objOf(
			"id", s.get("id"),
			"mid", s.get("mid"),
			"name", s.get("name"),
			"singers", singers,
			"singer", strings.Join(names, "/"),
			"album", album.get("name"),
			"albummid", album.get("mid"),
			"interval", s.get("interval"),
		))
	}

	rawCode := req0.get("code")
	code := jint(jissetDefault(rawCode, -1))

	out := objOf(
		"dirid", dirid,
		"uin", uin,
		"title", di.get("title"),
		"host_nick", di.get("host_nick"),
		"songnum", jissetDefault(di.get("songnum"), songs.length()),
		"total", jissetDefault(data.get("total_song_num"), songs.length()),
		"songs", songs,
	)
	return jstr(data.get("msg")), out, int(code)
}

func (s *server) handleDaily(w http.ResponseWriter, r *http.Request, isNewSong bool) {
	dirid := dailyDirDaily
	if isNewSong {
		dirid = dailyDirNewSong
	}
	if v := httpx.Q(r, "dirid"); v != "" {
		dirid = queryInt(r, "dirid")
	}
	uin := httpx.Q(r, "uin")

	msg, data, code := s.dailyRecommend(r.Context(), s.cookieText(r.Context()), dirid, uin)
	if code == -4 {
		httpx.Fail(w, 502, msg)
		return
	}
	httpx.OK0(w, data)
}
