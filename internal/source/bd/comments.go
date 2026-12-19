package bd

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

var bdCSTZone = time.FixedZone("CST", 8*3600)

func parseBodianCommentTimeMs(v any) int64 {
	if n := optInt64(v); n != nil && *n > 0 {
		if *n < 1_000_000_000_000 {
			return *n * 1000
		}
		return *n
	}
	if s, ok := v.(string); ok {
		s = strings.TrimSpace(s)
		if s == "" {
			return 0
		}
		for _, layout := range []string{
			"2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02",
			"06-01-02 15:04", "2006/01/02 15:04:05", "2006/01/02 15:04", "2006/01/02",
		} {
			if t, err := time.ParseInLocation(layout, s, bdCSTZone); err == nil {
				return t.UnixMilli()
			}
		}
	}
	return 0
}

func parseCommentWire(row obj) *Comment {
	if row == nil {
		return nil
	}
	content := jText(row, "content", "msg", "text", "commentContent")
	user := jObj(row, "userInfo", "userinfo", "user", "user_info")
	nickname := jText(user, "nickname", "name", "userName")
	if nickname == "" {
		nickname = jText(row, "nickname", "userName", "uname")
	}
	if nickname == "" {
		nickname = "波点乐迷"
	}
	uid := int64(0)
	if user != nil {
		uid = jIntVal(user, "id", "uid", "userId")
	}
	if uid <= 0 {
		uid = jIntVal(row, "uid", "userId", "user_id")
	}
	avatar := ""
	if user != nil {
		avatar = jText(user, "headImg", "headImgUrl", "avatar", "pic")
	}
	if avatar == "" {
		avatar = jText(row, "headImg", "headImgUrl", "avatar", "userPic")
	}
	commentID := jIntVal(row, "id", "commentId", "comment_id")
	if content == "" && commentID <= 0 {
		return nil
	}
	province := jText(row, "ipProvince", "province", "ip_province")
	city := jText(row, "ipCity", "city", "ip_city")
	location := province
	if city != "" && city != province {
		if location == "" {
			location = city
		} else {
			location = location + " " + city
		}
	}
	likeCount := jIntVal(row, "likeCount", "like_count", "praiseCount", "praise_count", "likedCount", "up")
	replyCount := jIntVal(row, "replyCount", "reply_count", "replyNum", "commentCount")
	return &Comment{
		ID:         commentID,
		Content:    content,
		User:       CommentUser{ID: uid, Nickname: nickname, AvatarURL: bdArtworkURL(avatar)},
		LikedCount: likeCount,
		Liked:      jBool(row, "liked", "isLiked", "is_liked", "praiseFlag", "hasLiked"),
		TimeMs:     parseBodianCommentTimeMs(firstTruthy(row["time"], row["createTime"], row["create_time"], row["publishTime"], row["publish_time"], row["date"])),
		Location:   location,
		ReplyCount: replyCount,
		OpaqueID:   jText(row, "opaqueId", "opaque_id", "commentOpaqueId"),
	}
}

const (
	bdCommentsCacheTTL = 10 * time.Minute
	bdCommentsCacheMax = 4
)

type bdCommentsCacheEntry struct {
	entries   []Comment
	total     int64
	fetchedAt time.Time
}

func (s *service) clearCommentsCache() {
	s.commentsMu.Lock()
	s.commentsCache = nil
	s.commentsMu.Unlock()
}

func (s *service) invalidateCommentsCache(musicID string) {
	s.commentsMu.Lock()
	delete(s.commentsCache, musicID)
	s.commentsMu.Unlock()
}

func (s *service) cachedComments(musicID string) ([]Comment, int64, bool) {
	s.commentsMu.Lock()
	defer s.commentsMu.Unlock()
	entry, ok := s.commentsCache[musicID]
	if !ok {
		return nil, 0, false
	}
	if time.Since(entry.fetchedAt) > bdCommentsCacheTTL {
		delete(s.commentsCache, musicID)
		return nil, 0, false
	}
	return entry.entries, entry.total, true
}

func (s *service) storeComments(musicID string, entries []Comment, total int64) {
	s.commentsMu.Lock()
	defer s.commentsMu.Unlock()
	if s.commentsCache == nil {
		s.commentsCache = make(map[string]bdCommentsCacheEntry)
	}
	if len(s.commentsCache) >= bdCommentsCacheMax {
		var oldestKey string
		var oldest time.Time
		for k, v := range s.commentsCache {
			if oldestKey == "" || v.fetchedAt.Before(oldest) {
				oldestKey, oldest = k, v.fetchedAt
			}
		}
		if oldestKey != "" {
			delete(s.commentsCache, oldestKey)
		}
	}
	s.commentsCache[musicID] = bdCommentsCacheEntry{entries: entries, total: total, fetchedAt: time.Now()}
}

// fetchAllComments 拉取某首歌曲的完整评论列表。上游 comments/v3/hot 会忽略
// pn/rn 一次性返回全部评论，因此这里用大响应体客户端拉取、缓存，并在本地
// 按 pn/rn 切片，避免每次分页都重复下载十几 MB 数据。
func (s *service) fetchAllComments(ctx context.Context, c *Credentials, musicID string) ([]Comment, int64, error) {
	if entries, total, ok := s.cachedComments(musicID); ok {
		return entries, total, nil
	}
	headers := map[string]string{"plat": "android"}
	params := [][2]string{
		{"moduleType", "2"},
		{"moduleId", musicID},
		{"pn", "1"},
		{"rn", "50"},
	}
	client := s.largeUp
	if client == nil {
		client = s.up
	}
	data, err := s.winAPIWith(ctx, client, 60*time.Second, http.MethodGet, "comments/v3/hot", params, nil, c, "", headers)
	if err != nil && bdIsSignedOut(err) {
		data, err = s.winAPIWith(ctx, client, 60*time.Second, http.MethodGet, "comments/v3/hot", params, nil, nil, "", headers)
	}
	if err != nil {
		return nil, 0, err
	}
	rows := jArray(data, "comment_list", "comments", "list", "commentList")
	entries := make([]Comment, 0, len(rows))
	seen := make(map[int64]bool, len(rows))
	for _, row := range rows {
		if cm := parseCommentWire(row); cm != nil {
			if cm.ID > 0 {
				if seen[cm.ID] {
					continue
				}
				seen[cm.ID] = true
			}
			entries = append(entries, *cm)
		}
	}
	total := jIntVal(data, "comment_total", "total", "commentTotal", "count")
	if total <= 0 && jInt64(data, "comment_total", "total", "commentTotal", "count") == nil {
		total = int64(len(entries))
	}
	if total < int64(len(entries)) {
		total = int64(len(entries))
	}
	s.storeComments(musicID, entries, total)
	return entries, total, nil
}

func (s *service) loadComments(ctx context.Context, c *Credentials, musicID string, page, size int) (*CommentsPage, error) {
	if page <= 0 {
		page = 1
	}
	if size <= 0 {
		size = 30
	}
	if size > 50 {
		size = 50
	}
	all, total, err := s.fetchAllComments(ctx, c, musicID)
	if err != nil {
		return nil, err
	}
	start := (page - 1) * size
	if start < 0 {
		start = 0
	}
	end := start + size
	if start > len(all) {
		start = len(all)
	}
	if end > len(all) {
		end = len(all)
	}
	entries := make([]Comment, end-start)
	copy(entries, all[start:end])
	hasMore := end < len(all)
	out := &CommentsPage{
		Entries:     entries,
		Total:       total,
		HasMore:     hasMore,
		RequestedPn: page,
	}
	if hasMore {
		out.NextPage = page + 1
	}
	return out, nil
}

func (s *service) publishComment(ctx context.Context, c *Credentials, musicID, content string) (*Comment, error) {
	content = strings.TrimSpace(content)
	if content == "" {
		return nil, errors.New("评论内容不能为空")
	}
	headers := map[string]string{"plat": "android"}
	data, err := s.winAPI(ctx, http.MethodPost, "comments/v3/publish", nil, map[string]any{
		"moduleType": 2,
		"moduleId":   musicID,
		"content":    content,
	}, c, "", headers)
	if err != nil {
		return nil, err
	}
	var cm *Comment
	if data != nil {
		if nested := jObj(data, "commentInfo", "comment_info", "comment"); nested != nil {
			cm = parseCommentWire(nested)
		}
		if cm == nil {
			cm = parseCommentWire(data)
		}
	}
	if cm == nil {
		profile := s.cachedProfile(c.UID)
		user := CommentUser{ID: jIntVal(obj{"uid": c.UID}, "uid"), Nickname: "我"}
		if profile != nil {
			if profile.Nickname != "" {
				user.Nickname = profile.Nickname
			}
			user.AvatarURL = profile.AvatarURL
		}
		cm = &Comment{
			ID:       time.Now().UnixMilli(),
			Content:  content,
			User:     user,
			TimeMs:   time.Now().UnixMilli(),
			Liked:    false,
			OpaqueID: "",
		}
	} else if strings.TrimSpace(cm.Content) == "" {
		cm.Content = content
	}
	s.invalidateCommentsCache(musicID)
	return cm, nil
}

func (s *service) likeComment(ctx context.Context, c *Credentials, musicID, commentID string, liked bool) error {
	cid, err := strconv.ParseInt(strings.TrimSpace(commentID), 10, 64)
	if err != nil || cid <= 0 {
		return errors.New("评论编号格式不正确")
	}
	uid, err := strconv.ParseInt(strings.TrimSpace(c.UID), 10, 64)
	if err != nil || uid <= 0 {
		return errors.New("波点账号 UID 无效")
	}
	if !positiveDigits(musicID) {
		return errors.New("波点歌曲编号格式不正确")
	}
	op := 2
	if liked {
		op = 1
	}
	headers := map[string]string{"plat": "android"}
	_, err = s.winAPI(ctx, http.MethodPost, "comments/v3/like", nil, map[string]any{
		"uid":        uid,
		"moduleType": 2,
		"moduleId":   musicID,
		"commentId":  cid,
		"op":         op,
	}, c, "", headers)
	if err == nil {
		s.invalidateCommentsCache(musicID)
	}
	return err
}
