package kg

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// commentIdentity mirrors KugouCommentsRepository.Identity.
type commentIdentity struct {
	Edition *Edition
	Mid     string
	Dfid    string
	UserID  string
	Token   string
}

func (s *service) commentIdentity() commentIdentity {
	cookie := s.creds.Cookie()
	values := cookieMap(cookie)
	edition := editionFromCookie(cookie)
	userID := strings.TrimSpace(values["userid"])
	token := strings.TrimSpace(values["token"])
	return commentIdentity{
		Edition: &edition,
		Mid:     firstNonEmpty(values["kg_mid"], s.commentsMid),
		Dfid:    firstNonEmpty(values["kg_dfid"], "-"),
		UserID:  userID,
		Token:   token,
	}
}

func (id commentIdentity) parameters() map[string]string {
	return map[string]string{
		"appid":      id.Edition.AppID,
		"clientver":  id.Edition.ClientVersion,
		"mid":        id.Mid,
		"dfid":       id.Dfid,
		"uuid":       "-",
		"clienttime": strconv.FormatInt(time.Now().Unix(), 10),
	}
}

var errKugouCommentSessionExpired = errors.New("酷狗登录已过期，请重新登录后重试")

func commentPageParams(mixID string, page int) map[string]string {
	return map[string]string{
		"code":              kugouCommentCode,
		"mixsongid":         mixID,
		"need_show_image":   "1",
		"p":                 strconv.Itoa(page),
		"pagesize":          strconv.Itoa(kugouCommentSize),
		"show_classify":     "1",
		"show_hotword_list": "1",
	}
}

func commentRequest(path string, params map[string]string, body string, router string) (string, map[string]string, []byte) {
	rawURL := buildURL("https://gateway.kugou.com"+path, params)
	headers := map[string]string{
		"User-Agent": kugouAndroidUA,
		"dfid":       params["dfid"],
		"mid":        params["mid"],
		"clienttime": params["clienttime"],
		"kg-rc":      "1",
		"kg-thash":   "5d816a0",
		"kg-rec":     "1",
		"kg-rf":      "B9EDA08A64250DEFFBCADDEE00F8F25F",
	}
	if router != "" {
		headers["x-router"] = router
	}
	var payload []byte
	if body != "" {
		payload = []byte(body)
		headers["Content-Type"] = "application/json; charset=UTF-8"
	}
	return rawURL, headers, payload
}

func commentValue(m map[string]any, keys ...string) string {
	if m == nil {
		return ""
	}
	for _, k := range keys {
		if s, ok := scalarText(m[k]); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

func commentRows(m map[string]any, keys ...string) []map[string]any {
	if m == nil {
		return nil
	}
	for _, k := range keys {
		if arr, ok := m[k].([]any); ok && len(arr) > 0 {
			out := make([]map[string]any, 0, len(arr))
			for _, raw := range arr {
				if obj, ok := raw.(map[string]any); ok {
					out = append(out, obj)
				}
			}
			return out
		}
	}
	return nil
}

func commentCount(m map[string]any, keys ...string) *int64 {
	var counts []int64
	for _, k := range keys {
		v := commentValue(m, k)
		if v == "" {
			continue
		}
		n, ok := parseLongLoose(v)
		if ok && n >= 0 {
			counts = append(counts, n)
		}
	}
	if len(counts) == 0 {
		return nil
	}
	for _, n := range counts {
		if n > 0 {
			v := n
			return &v
		}
	}
	v := counts[0]
	return &v
}

func commentHTTPURL(value string) string {
	v := strings.TrimSpace(value)
	if v == "" {
		return ""
	}
	if strings.HasPrefix(v, "//") {
		v = "https:" + v
	}
	u, err := url.Parse(v)
	if err != nil || u.Host == "" {
		return ""
	}
	if u.User != nil && (u.User.Username() != "" || func() bool { _, ok := u.User.Password(); return ok }()) {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return u.String()
	case "http":
		u.Scheme = "https"
		return u.String()
	default:
		return ""
	}
}

func checkKugouCommentResult(root map[string]any, fallback string, requireSuccess bool) error {
	status := commentValue(root, "status")
	codeText := commentValue(root, "error_code", "errcode", "err_code")
	var code *int64
	if codeText != "" {
		if n, ok := parseLongLoose(codeText); ok {
			code = &n
		}
	}
	if code != nil && (*code == 20017 || *code == 20018 || *code == 34175) {
		return errKugouCommentSessionExpired
	}
	if status == "0" || status == "false" || (code != nil && *code != 0 && *code != 200) {
		return errors.New(fallback)
	}
	if requireSuccess && status != "1" && status != "true" && (code == nil || *code != 200) &&
		strings.TrimSpace(commentValue(root, "addid", "id", "cmtid")) == "" {
		return errors.New("酷狗评论发送结果未确认，请先查看评论列表")
	}
	return nil
}

func (s *service) readKugouComments(ctx context.Context, path string, extra map[string]string) (map[string]any, error) {
	id := s.commentIdentity()
	root, err := s.readKugouCommentsWithIdentity(ctx, path, extra, id)
	if err != nil && errors.Is(err, errKugouCommentSessionExpired) && id.Token != "" {
		anon := id
		anon.UserID = ""
		anon.Token = ""
		return s.readKugouCommentsWithIdentity(ctx, path, extra, anon)
	}
	return root, err
}

func (s *service) readKugouCommentsWithIdentity(ctx context.Context, path string, extra map[string]string, id commentIdentity) (map[string]any, error) {
	params := id.parameters()
	for k, v := range extra {
		params[k] = v
	}
	if id.UserID != "" {
		params["userid"] = id.UserID
	}
	if id.Token != "" {
		params["token"] = id.Token
	}
	params["signature"] = kugouAndroidSignature(params, "", id.Edition.AndroidSalt)
	rawURL, headers, _ := commentRequest(path, params, "", "")
	root, err := s.kugouCallJSON(ctx, http.MethodPost, rawURL, headers, nil, "酷狗评论加载失败")
	if err != nil {
		return nil, err
	}
	if err := checkKugouCommentResult(root, "酷狗评论加载失败", false); err != nil {
		return nil, err
	}
	return root, nil
}

// loadCommentsPage mirrors KugouCommentsRepository.loadPage.
func (s *service) loadCommentsPage(ctx context.Context, mixID string, page int) (*CommentsPage, error) {
	extra := commentPageParams(mixID, page)
	extra["ver"] = "6"
	extra["extdata"] = "0"
	root, err := s.readKugouComments(ctx, "/mcomment/v1/cmtlist", extra)
	if err != nil {
		return nil, err
	}
	return parseKugouCommentsPage(root, page)
}

// loadCommentFloor mirrors KugouCommentsRepository.loadFloor.
func (s *service) loadCommentFloor(ctx context.Context, mixID, childrenID, threadID string, page int) (*CommentFloor, error) {
	extra := commentPageParams(mixID, page)
	extra["childrenid"] = childrenID
	extra["tid"] = threadID
	root, err := s.readKugouComments(ctx, "/mcomment/v1/hot_replylist", extra)
	if err != nil {
		return nil, err
	}
	return parseKugouCommentFloor(root, page), nil
}

// CommentPostRequest is the input for posting a root comment or a reply.
type CommentPostRequest struct {
	MixID               string
	ChildrenID          string
	ChildrenName        string
	Content             string
	IsOwnerReply        bool
	OwnerThreadID       string
	NestedReplyID       int64
	NestedReplyNickname string
	NestedReplyContent  string
	ExpectedUserID      string
}

// postComment mirrors KugouCommentsRepository.post.
func (s *service) postComment(ctx context.Context, req CommentPostRequest) error {
	content := strings.TrimSpace(req.Content)
	if content == "" {
		return errors.New("评论内容不能为空")
	}
	id := s.commentIdentity()
	if id.UserID == "" || id.Token == "" {
		return errors.New("请先登录酷狗音乐")
	}
	if req.ExpectedUserID != "" && id.UserID != req.ExpectedUserID {
		return errors.New("酷狗账号已变化，请重新确认后发送")
	}
	var body string
	operation := map[string]string{}
	if !req.IsOwnerReply {
		body = fmt.Sprintf(`{"data":{"content":%s,"album_audio_id":%s,"images":[]}}`,
			mustJSONString(content), mustJSONString(req.MixID))
		operation["r"] = "commentsv3/add"
	} else {
		replyContent := content
		isT := "1"
		pid := "0"
		if req.NestedReplyID > 0 || req.NestedReplyNickname != "" {
			replyContent = content + "//@" + req.NestedReplyNickname + ":" + req.NestedReplyContent
			isT = "0"
			pid = strconv.FormatInt(req.NestedReplyID, 10)
		}
		operation["r"] = "commentsv2/reply"
		operation["content"] = replyContent
		operation["tid"] = req.OwnerThreadID
		operation["is_t"] = isT
		operation["pid"] = pid
	}
	standard := id.parameters()
	key := md5HexText(id.Edition.AppID + id.Edition.AndroidSalt + id.Edition.ClientVersion +
		standard["clienttime"] + id.Mid + body)
	params := map[string]string{}
	for k, v := range standard {
		params[k] = v
	}
	for k, v := range operation {
		params[k] = v
	}
	params["code"] = kugouCommentCode
	params["childrenid"] = req.ChildrenID
	if strings.TrimSpace(req.ChildrenName) != "" {
		params["childrenname"] = req.ChildrenName
	}
	params["kugouid"] = id.UserID
	params["clienttoken"] = id.Token
	params["ver"] = "6"
	params["key"] = key
	rawURL, headers, payload := commentRequest("/index.php", params, body, "m.comment.service.kugou.com")
	root, err := s.kugouCallJSON(ctx, http.MethodPost, rawURL, headers, payload, "酷狗评论发送结果未确认，请先查看评论列表")
	if err != nil {
		return err
	}
	return checkKugouCommentResult(root, "酷狗未接受这条评论", true)
}

func mustJSONString(s string) string {
	b, _ := marshalJSONNoEscape(s)
	return string(b)
}

func commentTargetOf(row map[string]any) *CommentTarget {
	id := commentValue(row, "special_child_id", "childrenid")
	if id == "" || id == "0" {
		return nil
	}
	return &CommentTarget{ID: id, Name: commentValue(row, "special_child_name", "song_show_text")}
}

func commentReply(row map[string]any, id int64) Comment {
	nickname := commentValue(row, "user_name", "username", "nickname")
	if nickname == "" {
		nickname = "酷狗用户"
	}
	avatarRaw := strings.ReplaceAll(commentValue(row, "user_pic"), "{size}", "100")
	rawTime := commentValue(row, "addtime", "time")
	var timeMs int64
	if n, ok := parseLongLoose(rawTime); ok {
		if n >= 1 && n <= 9_999_999_999 {
			timeMs = n * 1000
		} else {
			timeMs = n
		}
	} else if rawTime != "" {
		if t, err := time.ParseInLocation("2006-01-02 15:04:05", rawTime, time.FixedZone("CST", 8*3600)); err == nil {
			timeMs = t.UnixMilli()
		}
	}
	var images []CommentImage
	for _, img := range commentRows(row, "images", "image_list", "img_list") {
		u := commentHTTPURL(commentValue(img, "url", "pic", "img_url"))
		if u == "" {
			continue
		}
		ci := CommentImage{URL: u}
		if w, ok := kgCatalogInt(img, "width"); ok && w > 0 {
			ci.Width = w
		}
		if h, ok := kgCatalogInt(img, "height"); ok && h > 0 {
			ci.Height = h
		}
		images = append(images, ci)
	}
	userID := id
	if n, ok := parseLongLoose(commentValue(row, "user_id", "userid", "kugouid")); ok {
		userID = n
	}
	likeObj := objAt(row, "like")
	likeCountRaw := commentValue(likeObj, "count")
	if likeCountRaw == "" {
		likeCountRaw = commentValue(row, "like_count")
	}
	likedCount, _ := parseLongLoose(likeCountRaw)
	likeFlag := commentValue(likeObj, "haslike")
	loc := commentValue(row, "ip_location", "ip_city", "location")
	c := Comment{
		ID:         id,
		Content:    commentValue(row, "content"),
		User:       CommentUser{ID: userID, Nickname: nickname, AvatarURL: commentHTTPURL(avatarRaw)},
		LikedCount: likedCount,
		Liked:      likeFlag == "true" || likeFlag == "1",
		TimeMs:     timeMs,
		Images:     images,
	}
	if loc != "" {
		c.Location = loc
	}
	return c
}

func moreComments(received, page int, total *int64) bool {
	if received <= 0 {
		return false
	}
	if total != nil && *total > 0 {
		return int64(page)*int64(kugouCommentSize) < *total
	}
	return received >= kugouCommentSize
}

// parseKugouCommentsPage mirrors parseKugouCommentsPage.
func parseKugouCommentsPage(root map[string]any, page int) (*CommentsPage, error) {
	data := objAt(root, "data")
	if data == nil {
		data = root
	}
	rows := commentRows(data, "list", "comments", "weightList")
	total := commentCount(data, "count", "combine_count", "total")
	if total == nil && len(rows) == 0 {
		if _, ok := data["list"].([]any); !ok {
			return nil, errors.New("酷狗没有返回有效的评论列表")
		}
	}
	defaultTarget := commentValue(data, "childrenid")
	if defaultTarget == "0" {
		defaultTarget = ""
	}
	name := commentValue(data, "childrenname")
	if name == "" && defaultTarget != "" {
		for _, row := range rows {
			if commentValue(row, "special_child_id", "childrenid") == defaultTarget {
				name = commentValue(row, "special_child_name", "song_show_text")
				break
			}
		}
	}
	var target *CommentTarget
	if defaultTarget != "" {
		target = &CommentTarget{ID: defaultTarget, Name: name}
	} else if len(rows) > 0 {
		target = commentTargetOf(rows[0])
	}
	var entries []Comment
	seen := map[int64]bool{}
	for _, row := range rows {
		id, ok := parseLongLoose(commentValue(row, "id", "cmtid", "cid"))
		if !ok || id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		reply := commentReply(row, id)
		replyCount, _ := parseLongLoose(commentValue(row, "reply_count", "reply_num", "replycount"))
		reply.ReplyCount = replyCount
		threadID := commentValue(row, "tid")
		if threadID == "" || threadID == "0" {
			threadID = strconv.FormatInt(id, 10)
		}
		reply.ThreadID = threadID
		rowTarget := commentTargetOf(row)
		if rowTarget != nil {
			if target != nil && rowTarget.ID == target.ID && rowTarget.Name == "" {
				reply.Target = target
			} else {
				reply.Target = rowTarget
			}
		} else {
			reply.Target = target
		}
		entries = append(entries, reply)
	}
	if len(rows) > 0 && len(entries) == 0 {
		return nil, errors.New("酷狗缺少评论编号，请稍后重试")
	}
	totalOut := int64(len(entries))
	if total != nil {
		totalOut = *total
	}
	return &CommentsPage{
		Entries: entries,
		Total:   totalOut,
		HasMore: moreComments(len(rows), page, total),
		Target:  target,
	}, nil
}

// parseKugouCommentFloor mirrors parseKugouCommentFloor.
func parseKugouCommentFloor(root map[string]any, page int) *CommentFloor {
	data := objAt(root, "data")
	if data == nil {
		data = root
	}
	rows := commentRows(data, "list", "reply_list", "replies", "comments", "weightList")
	total := commentCount(data, "comments_num", "count", "reply_count", "total", "combine_count")
	if total == nil && len(rows) == 0 {
		if _, ok := data["list"].([]any); !ok {
			return &CommentFloor{Replies: []Comment{}}
		}
	}
	var replies []Comment
	seen := map[int64]bool{}
	for _, row := range rows {
		id, ok := parseLongLoose(commentValue(row, "id", "cmtid", "cid", "reply_id"))
		if !ok || id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		reply := commentReply(row, id)
		reply.IsReply = true
		replies = append(replies, reply)
	}
	totalOut := int64(len(replies))
	if total != nil {
		totalOut = *total
	}
	if replies == nil {
		replies = []Comment{}
	}
	return &CommentFloor{Replies: replies, Total: totalOut, HasMore: moreComments(len(rows), page, total)}
}
