package bd

import (
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	bdSourceName       = "bodian"
	BDAPIPrefix        = "/bd"
	BodianPlaylistRaw  = "bodian_playlist_raw_id"
	BodianPlaylistSrc  = "bodian_playlist_source"
	BodianPlaylistPic  = "bodian_playlist_pic"
	BodianPlaylistDesc = "bodian_playlist_description"
	BodianPublicFlag   = "bodian_public_playlist"
)

// 波点歌单来源类型。
const (
	BDPlaylistOthers   = 4
	BDPlaylistOwn      = 5
	BDPlaylistAlbum    = 6
	BDPlaylistArtist   = 7
	BDPlaylistFavorite = 13
)

// Quality 为波点播放档位。
type Quality string

const (
	QualityLossless Quality = "LOSSLESS"
	QualityHigh     Quality = "HIGH"
	QualityStandard Quality = "STANDARD"
)

func parseRequestedQuality(value string) (Quality, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "":
		return QualityLossless, true
	case "lossless", "flac", "sq", "无损", "highest":
		return QualityLossless, true
	case "high", "hq", "320", "320k", "exhigh", "极高":
		return QualityHigh, true
	case "standard", "std", "normal", "128", "128k", "标准":
		return QualityStandard, true
	}
	for _, q := range []Quality{QualityLossless, QualityHigh, QualityStandard} {
		if strings.EqualFold(string(q), strings.TrimSpace(value)) {
			return q, true
		}
	}
	return "", false
}

func qualityRank(q Quality) int {
	switch q {
	case QualityLossless:
		return 3
	case QualityHigh:
		return 2
	default:
		return 1
	}
}

func bodianBitratePlan(q Quality) []int {
	switch q {
	case QualityLossless:
		return []int{2000, 20000, 320, 128}
	case QualityHigh:
		return []int{320, 128}
	default:
		return []int{128}
	}
}

func qualityLabel(q Quality) string {
	switch q {
	case QualityLossless:
		return "无损音质"
	case QualityHigh:
		return "极高 HQ"
	default:
		return "标准"
	}
}

// ArtistRef 歌手信息。
type ArtistRef struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	ArtworkURL string   `json:"artworkUrl,omitempty"`
	SongCount  *int     `json:"songCount,omitempty"`
	AlbumCount *int     `json:"albumCount,omitempty"`
	Aliases    []string `json:"aliases,omitempty"`
}

// AlbumRef 专辑信息。
type AlbumRef struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	ArtistName  string      `json:"artistName,omitempty"`
	ArtworkURL  string      `json:"artworkUrl,omitempty"`
	ReleaseDate string      `json:"releaseDate,omitempty"`
	SongCount   *int        `json:"songCount,omitempty"`
	Intro       string      `json:"intro,omitempty"`
	Artists     []ArtistRef `json:"artists,omitempty"`
}

// Song 为标准化后的波点曲目模型。
type Song struct {
	ID             string            `json:"id"`
	Title          string            `json:"title"`
	Artist         string            `json:"artist"`
	Album          string            `json:"album"`
	AlbumID        string            `json:"albumId,omitempty"`
	DurationMs     int64             `json:"durationMs"`
	ClimaxStartMs  int64             `json:"climaxStartMs,omitempty"`
	ClimaxEndMs    int64             `json:"climaxEndMs,omitempty"`
	Source         string            `json:"source"`
	RemoteID       string            `json:"remoteId,omitempty"`
	ArtworkURL     string            `json:"artworkUrl,omitempty"`
	Track          int               `json:"track,omitempty"`
	CatalogArtists []ArtistRef       `json:"catalogArtists,omitempty"`
	CatalogAlbum   *AlbumRef         `json:"catalogAlbum,omitempty"`
	PlatformData   map[string]string `json:"platformData,omitempty"`
}

func (s *Song) ensurePlatform() {
	if s.PlatformData == nil {
		s.PlatformData = map[string]string{}
	}
}

// Track 为 /api/stream 返回的播放载荷。
type Track struct {
	OK                   bool   `json:"ok"`
	URL                  string `json:"url,omitempty"`
	Song                 Song   `json:"song"`
	ArtworkURL           string `json:"artworkUrl,omitempty"`
	DurationMs           int64  `json:"durationMs"`
	IsTrial              bool   `json:"isTrial"`
	RequestedQuality     string `json:"requestedQuality,omitempty"`
	ResolvedQuality      string `json:"resolvedQuality,omitempty"`
	ResolvedQualityLabel string `json:"resolvedQualityLabel,omitempty"`
	Bitrate              int64  `json:"bitrate"`
	Format               string `json:"format,omitempty"`
	Endpoint             string `json:"endpoint,omitempty"`
	Message              string `json:"message,omitempty"`
}

// SearchResult 为统一分页响应。
type SearchResult[T any] struct {
	Items      []T    `json:"items"`
	NextOffset *int   `json:"nextOffset,omitempty"`
	Total      *int64 `json:"total,omitempty"`
}

// Playlist 为波点歌单信息。
type Playlist struct {
	ID           string            `json:"id"`
	RawID        string            `json:"rawId,omitempty"`
	SourceType   int               `json:"sourceType,omitempty"`
	Name         string            `json:"name"`
	TrackCount   int               `json:"trackCount"`
	ArtworkURL   string            `json:"artworkUrl,omitempty"`
	Writable     bool              `json:"writable"`
	Owned        bool              `json:"owned"`
	Favorite     bool              `json:"favorite"`
	CreatorName  string            `json:"creatorName,omitempty"`
	Description  string            `json:"description,omitempty"`
	PlatformData map[string]string `json:"platformData,omitempty"`
}

// PlaylistDetail 为带曲目的歌单。
type PlaylistDetail struct {
	Playlist
	Songs           []Song `json:"songs"`
	Total           int    `json:"total"`
	EffectiveSource int    `json:"effectiveSource,omitempty"`
}

// ArtistDetail 为歌手详情。
type ArtistDetail struct {
	Artist ArtistRef `json:"artist"`
	Intro  string    `json:"intro,omitempty"`
}

// AlbumDetail 为专辑详情及首屏曲目。
type AlbumDetail struct {
	Album AlbumRef           `json:"album"`
	Songs SearchResult[Song] `json:"songs"`
	Intro string             `json:"intro,omitempty"`
}

// Session 为账号状态。
type Session struct {
	LoggedIn  bool   `json:"loggedIn"`
	UserID    string `json:"userId,omitempty"`
	Nickname  string `json:"nickname,omitempty"`
	AvatarURL string `json:"avatarUrl,omitempty"`
	VIPType   int    `json:"vipType"`
	VIPKnown  bool   `json:"vipKnown"`
	UpdatedAt string `json:"updatedAt,omitempty"`
	Message   string `json:"message,omitempty"`
}

// CommentUser 评论用户。
type CommentUser struct {
	ID        int64  `json:"id"`
	Nickname  string `json:"nickname"`
	AvatarURL string `json:"avatarUrl,omitempty"`
}

// Comment 评论条目。
type Comment struct {
	ID         int64       `json:"id"`
	Content    string      `json:"content"`
	User       CommentUser `json:"user"`
	LikedCount int64       `json:"likedCount"`
	Liked      bool        `json:"liked"`
	TimeMs     int64       `json:"time"`
	Location   string      `json:"location,omitempty"`
	ReplyCount int64       `json:"replyCount"`
	OpaqueID   string      `json:"opaqueId,omitempty"`
}

// CommentsPage 评论分页。
type CommentsPage struct {
	Entries     []Comment `json:"entries"`
	Total       int64     `json:"total"`
	HasMore     bool      `json:"hasMore"`
	NextPage    int       `json:"nextPage,omitempty"`
	RequestedPn int       `json:"-"`
}

// DailyResult 每日推荐结果。
type DailyResult struct {
	Songs  []Song `json:"songs"`
	Title  string `json:"title,omitempty"`
	Source string `json:"source,omitempty"`
}

type accountProfile struct {
	UID       string `json:"uid"`
	Nickname  string `json:"nickname,omitempty"`
	AvatarURL string `json:"avatarUrl,omitempty"`
	VIPType   int    `json:"vipType"`
	VIPKnown  bool   `json:"vipKnown"`
	UpdatedAt int64  `json:"updatedAt"`
}

func profileUpdatedAt(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).Format(time.RFC3339)
}

// ---------------------------------------------------------------------------
// JSON 字段读取工具
// ---------------------------------------------------------------------------

func jText(m obj, keys ...string) string {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch x := v.(type) {
		case string:
			if s := strings.TrimSpace(x); s != "" && !strings.EqualFold(s, "null") {
				return s
			}
		case json.Number:
			if s := strings.TrimSpace(x.String()); s != "" {
				return s
			}
		case float64:
			if !math.IsNaN(x) && !math.IsInf(x, 0) {
				return strconv.FormatInt(int64(x), 10)
			}
		case int:
			return strconv.Itoa(x)
		case int64:
			return strconv.FormatInt(x, 10)
		}
	}
	return ""
}

func jTextRaw(m obj, keys ...string) string {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		if s, ok := v.(string); ok {
			if strings.TrimSpace(s) != "" {
				return s
			}
		}
	}
	return ""
}

func optInt64(v any) *int64 {
	if f, ok := jsonNumber(v); ok && !math.IsNaN(f) && !math.IsInf(f, 0) {
		n := int64(f)
		return &n
	}
	if s, ok := v.(string); ok {
		s = strings.TrimSpace(s)
		if s == "" {
			return nil
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return &n
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			n := int64(f)
			return &n
		}
	}
	return nil
}

func jInt64(m obj, keys ...string) *int64 {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if n := optInt64(v); n != nil {
				return n
			}
		}
	}
	return nil
}

func jIntVal(m obj, keys ...string) int64 {
	if n := jInt64(m, keys...); n != nil {
		return *n
	}
	return 0
}

func jInt(m obj, keys ...string) int {
	return int(jIntVal(m, keys...))
}

func optBool(v any) *bool {
	switch x := v.(type) {
	case bool:
		b := x
		return &b
	case string:
		s := strings.ToLower(strings.TrimSpace(x))
		switch s {
		case "true", "1", "yes", "y", "on":
			b := true
			return &b
		case "false", "0", "no", "n", "off", "":
			b := false
			return &b
		}
	case json.Number:
		if f, err := x.Float64(); err == nil {
			b := f != 0
			return &b
		}
	case float64:
		b := x != 0
		return &b
	case int:
		b := x != 0
		return &b
	case int64:
		b := x != 0
		return &b
	}
	return nil
}

func jBoolPtr(m obj, keys ...string) *bool {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if b := optBool(v); b != nil {
				return b
			}
		}
	}
	return nil
}

func jBool(m obj, keys ...string) bool {
	if b := jBoolPtr(m, keys...); b != nil {
		return *b
	}
	return false
}

func jObj(m obj, keys ...string) obj {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if o, ok := v.(map[string]any); ok && o != nil {
				return o
			}
		}
	}
	return nil
}

func jArray(m obj, keys ...string) []obj {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		arr, ok := v.([]any)
		if !ok {
			continue
		}
		out := make([]obj, 0, len(arr))
		for _, it := range arr {
			if o, ok := it.(map[string]any); ok && o != nil {
				out = append(out, o)
			}
		}
		return out
	}
	return nil
}

var (
	bdAlbumCoverSizeRe = regexp.MustCompile(`(/star/albumcover/)\d+(/)`)
	bdStarHeadSizeRe   = regexp.MustCompile(`(/star/starheads/)\d+(/)`)
	bdQQCoverSizeRe    = regexp.MustCompile(`(p\.qpic\.cn/music_cover/[^/?#]+/)\d+`)
)

func bdArtworkURL(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" {
		return ""
	}
	if strings.HasPrefix(v, "//") {
		v = "https:" + v
	}
	if strings.HasPrefix(strings.ToLower(v), "http://") {
		v = "https://" + v[len("http://"):]
	}
	v = bdAlbumCoverSizeRe.ReplaceAllString(v, "${1}1500${2}")
	v = bdStarHeadSizeRe.ReplaceAllString(v, "${1}1000${2}")
	v = bdQQCoverSizeRe.ReplaceAllString(v, "${1}1000")
	return v
}

func bdSafeStreamURL(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" {
		return ""
	}
	if strings.HasPrefix(v, "//") {
		v = "https:" + v
	}
	if strings.HasPrefix(strings.ToLower(v), "http://") {
		v = "https://" + v[len("http://"):]
	}
	if !strings.HasPrefix(strings.ToLower(v), "https://") {
		return ""
	}
	return v
}

func positiveDigits(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return err == nil && n > 0
}

func rawIDText(m obj, keys ...string) string {
	if n := jInt64(m, keys...); n != nil && *n > 0 {
		return strconv.FormatInt(*n, 10)
	}
	for _, k := range keys {
		if v, ok := m[k].(string); ok {
			v = strings.TrimSpace(v)
			if positiveDigits(v) {
				return v
			}
		}
	}
	return ""
}

// ---------------------------------------------------------------------------
// 解析上游模型
// ---------------------------------------------------------------------------

func bdDurationMs(v any) int64 {
	n := optInt64(v)
	if n == nil || *n <= 0 {
		return 0
	}
	if *n > 36000 {
		return *n
	}
	return *n * 1000
}

func parseArtistRef(wire obj) *ArtistRef {
	if wire == nil {
		return nil
	}
	id := rawIDText(wire, "id", "artistId", "artist_id", "arId", "memberId")
	name := jText(wire, "name", "artist", "artistName", "arName")
	if name == "" && id == "" {
		return nil
	}
	out := ArtistRef{
		ID:         id,
		Name:       name,
		ArtworkURL: bdArtworkURL(jText(wire, "pic", "artistPic", "headImg", "avatar", "pic300", "pic120", "img")),
	}
	if n := jInt64(wire, "musicCount", "songCount", "songNum", "musicCnt", "musicNum", "total"); n != nil && *n >= 0 {
		v := int(*n)
		out.SongCount = &v
	}
	if n := jInt64(wire, "albumCount", "albumNum", "albumCnt"); n != nil && *n >= 0 {
		v := int(*n)
		out.AlbumCount = &v
	}
	if alias := strings.TrimSpace(jText(wire, "aliasName", "alias")); alias != "" {
		for _, p := range strings.FieldsFunc(alias, func(r rune) bool { return r == ',' || r == '，' || r == '/' || r == ';' || r == '、' }) {
			if p = strings.TrimSpace(p); p != "" {
				out.Aliases = append(out.Aliases, p)
			}
		}
	}
	return &out
}

func parseArtistsWire(wire obj) []ArtistRef {
	var out []ArtistRef
	seen := map[string]bool{}
	for _, it := range jArray(wire, "artists", "artistList", "singerList", "arList") {
		a := parseArtistRef(it)
		if a == nil {
			continue
		}
		key := a.ID
		if key == "" {
			key = "name:" + a.Name
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, *a)
	}
	if len(out) == 0 && jText(wire, "artist", "artistName", "ar") != "" {
		fallback := obj{
			"artistId":  firstTruthy(wire["artistId"], wire["artist_id"], wire["arId"]),
			"artist":    firstTruthy(wire["artist"], wire["artistName"], wire["ar"]),
			"artistPic": firstTruthy(wire["artistPic"], wire["artist_pic"], wire["arPic"]),
		}
		if a := parseArtistRef(fallback); a != nil {
			out = append(out, *a)
		}
	}
	return out
}

func parseAlbumRef(wire obj) *AlbumRef {
	if wire == nil {
		return nil
	}
	id := rawIDText(wire, "id", "albumId", "album_id", "alId")
	name := jText(wire, "name", "album", "albumName", "alName", "title")
	if name == "" && id == "" {
		return nil
	}
	out := AlbumRef{
		ID:          id,
		Name:        name,
		ArtistName:  jText(wire, "artist", "artistName", "author", "arName"),
		ArtworkURL:  bdArtworkURL(jText(wire, "pic", "albumPic", "albumPic120", "cover", "img", "alPic")),
		ReleaseDate: jText(wire, "releaseDate", "publishTime", "pubTime", "release_time", "publish_time", "time"),
		Intro:       jText(wire, "info", "intro", "description", "desc", "albumInfo"),
		Artists:     parseArtistsWire(wire),
	}
	if n := jInt64(wire, "musicCount", "songCount", "songNum", "musicNum", "total", "count"); n != nil && *n >= 0 {
		v := int(*n)
		out.SongCount = &v
	}
	if out.ArtistName == "" && len(out.Artists) > 0 {
		out.ArtistName = out.Artists[0].Name
	}
	return &out
}

func parseSongWire(wire obj) *Song {
	if wire == nil {
		return nil
	}
	musicID := rawIDText(wire, "id", "musicId", "music_id", "rid", "audioId", "songId")
	title := jText(wire, "name", "title", "songName", "musicName")
	if musicID == "" && title == "" {
		return nil
	}
	if musicID == "" {
		return nil
	}
	artists := parseArtistsWire(wire)
	artistName := jText(wire, "artist", "artistName", "author", "singer", "ar")
	if artistName == "" && len(artists) > 0 {
		names := make([]string, 0, len(artists))
		for _, a := range artists {
			if a.Name != "" {
				names = append(names, a.Name)
			}
		}
		artistName = strings.Join(names, "/")
	}
	if artistName == "" {
		artistName = "未知歌手"
	}
	albumName := jText(wire, "album", "albumName", "al", "alName")
	albumID := rawIDText(wire, "albumId", "album_id", "alId")
	artwork := bdArtworkURL(jText(wire, "albumPic", "albumPicture", "pic", "cover", "img", "albumPic120"))
	if artwork == "" && len(artists) > 0 {
		artwork = artists[0].ArtworkURL
	}
	song := &Song{
		ID:             musicID,
		Title:          title,
		Artist:         artistName,
		Album:          albumName,
		AlbumID:        albumID,
		DurationMs:     bdDurationMs(firstTruthy(wire["duration"], wire["durationMs"], wire["duration_ms"], wire["length"], wire["timeLength"])),
		Source:         bdSourceName,
		RemoteID:       musicID,
		ArtworkURL:     artwork,
		CatalogArtists: artists,
		PlatformData:   map[string]string{"bodian_id": musicID},
	}
	if albumID != "" || albumName != "" {
		song.CatalogAlbum = &AlbumRef{
			ID:         albumID,
			Name:       albumName,
			ArtistName: artistName,
			ArtworkURL: bdArtworkURL(jText(wire, "albumPic", "albumPicture", "pic", "cover", "img")),
			Artists:    artists,
		}
	}
	if track := jInt64(wire, "track", "trackNo", "trackNoDesc"); track != nil && *track > 0 {
		song.Track = int(*track)
	}
	if v := rawIDText(wire, "artistId", "artist_id", "arId"); v != "" {
		song.PlatformData["artist_id"] = v
	}
	if v := jText(wire, "pay", "payType", "isPay", "vip", "isVip"); v != "" {
		song.PlatformData["bodian_pay"] = v
	}
	if v := jText(wire, "quality", "qualityType"); v != "" {
		song.PlatformData["bodian_quality"] = v
	}
	// Bodian's feed/detail payloads carry chorus bounds in payInfo.
	pay := jObj(wire, "payInfo", "pay_info")
	start := jInt64(pay, "refrain_start", "refrainStart", "climax_start", "climaxStart")
	end := jInt64(pay, "refrain_end", "refrainEnd", "climax_end", "climaxEnd")
	if start == nil {
		start = jInt64(wire, "refrain_start", "refrainStart", "climax_start", "climaxStart")
	}
	if end == nil {
		end = jInt64(wire, "refrain_end", "refrainEnd", "climax_end", "climaxEnd")
	}
	if start != nil && end != nil && *start > 0 && *end > *start {
		song.ClimaxStartMs = *start
		song.ClimaxEndMs = *end
	}
	return song
}

func parsePlaylistWire(wire obj, forcedSource *int, owned, favorite, publicCatalog bool) *Playlist {
	if wire == nil {
		return nil
	}
	rawID := rawIDText(wire, "id", "playlistId", "playListId", "playlist_id", "play_list_id")
	if rawID == "" {
		return nil
	}
	name := jText(wire, "name", "title", "playlistName")
	if name == "" && favorite {
		name = "我喜欢的音乐"
	}
	if name == "" {
		return nil
	}
	sourceType := 0
	if forcedSource != nil && *forcedSource > 0 {
		sourceType = *forcedSource
	} else {
		sourceType = int(jIntVal(wire, "sourceType", "source_type", "source"))
		if sourceType <= 0 {
			if favorite || owned {
				sourceType = BDPlaylistOwn
			} else {
				sourceType = BDPlaylistOthers
			}
		}
	}
	rawPic := jText(wire, "pic", "cover", "img", "picUrl", "coverUrl")
	if rawPic == "" {
		if pics := jArray(wire, "musicPics", "pics"); len(pics) > 0 {
			first := pics[0]
			rawPic = jText(first, "pic", "url", "img")
		}
	}
	platform := map[string]string{
		BodianPlaylistRaw: rawID,
		BodianPlaylistSrc: strconv.Itoa(sourceType),
	}
	if rawPic != "" {
		platform[BodianPlaylistPic] = rawPic
	}
	if desc := jText(wire, "description", "desc", "info"); desc != "" {
		platform[BodianPlaylistDesc] = desc
	}
	if creatorID := rawIDText(wire, "creatorId", "creator_id", "uid"); creatorID != "" {
		platform["bodian_creator_id"] = creatorID
	}
	if publicCatalog {
		platform[BodianPublicFlag] = "true"
	}
	trackCount := jInt(wire, "musicCount", "musicCnt", "musicnum", "musicNum", "songCount", "songNum", "total", "count", "music_count", "song_count", "trackCount")
	return &Playlist{
		ID:           playlistID(sourceType, rawID),
		RawID:        rawID,
		SourceType:   sourceType,
		Name:         name,
		TrackCount:   trackCount,
		ArtworkURL:   bdArtworkURL(rawPic),
		Writable:     owned && !publicCatalog,
		Owned:        owned && !publicCatalog,
		Favorite:     favorite && !publicCatalog,
		CreatorName:  jText(wire, "creatorName", "creator_name", "uname", "userName", "nickname"),
		Description:  jText(wire, "description", "desc", "info"),
		PlatformData: platform,
	}
}

func playlistID(sourceType int, rawID string) string {
	return "pl-" + strconv.Itoa(sourceType) + "-" + strings.TrimSpace(rawID)
}

// parsePlaylistID supports "pl-<sourceType>-<rawId>" and bare numeric ids.
func parsePlaylistID(id string) (sourceType int, rawID string, ok bool) {
	v := strings.TrimSpace(id)
	if v == "" {
		return 0, "", false
	}
	if positiveDigits(v) {
		return 0, v, true
	}
	if !strings.HasPrefix(v, "pl-") {
		return 0, "", false
	}
	parts := strings.Split(v, "-")
	if len(parts) != 3 || parts[0] != "pl" || !positiveDigits(parts[2]) {
		return 0, "", false
	}
	st, err := strconv.Atoi(parts[1])
	if err != nil || st < 0 {
		return 0, "", false
	}
	return st, parts[2], true
}
