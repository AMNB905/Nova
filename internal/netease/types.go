package netease

import (
	"encoding/json"
	"strings"
)

// 数据模型。字段名与网易云原始 JSON 对齐，便于调用方直接透传。

// Artist 歌手。
type Artist struct {
	ID        int64    `json:"id"`
	Name      string   `json:"name"`
	PicURL    string   `json:"picUrl"`
	Img1v1URL string   `json:"img1v1Url"`
	Alias     []string `json:"alias"`
	BriefDesc string   `json:"briefDesc"`
	AlbumSize int      `json:"albumSize"`
	MusicSize int      `json:"musicSize"`
}

// Album 专辑。
type Album struct {
	ID          int64    `json:"id"`
	Name        string   `json:"name"`
	PicURL      string   `json:"picUrl"`
	BlurPicURL  string   `json:"blurPicUrl"`
	Company     string   `json:"company"`
	Description string   `json:"description"`
	PublishTime int64    `json:"publishTime"`
	Size        int      `json:"size"`
	SubType     string   `json:"subType"`
	Alias       []string `json:"alias"`
	Artists     []Artist `json:"artists"`
}

// AudioMeta 单个音质档的元信息。
//
// 上游两套字段风格：music/detail 用 bitrate/playTime，v3/song/detail 用 br，
// 这里都收，取值统一走 BPS()。
type AudioMeta struct {
	Bitrate   int    `json:"bitrate"`
	Br        int    `json:"br"`
	PlayTime  int64  `json:"playTime"`
	Size      int64  `json:"size"`
	Extension string `json:"extension"`
	SR        int    `json:"sr"`
	DFSID     int64  `json:"dfsId"`
}

// BPS 返回该档码率（bps），兼容 br/bitrate 两种字段。
func (a *AudioMeta) BPS() int {
	if a == nil {
		return 0
	}
	if a.Bitrate > 0 {
		return a.Bitrate
	}
	return a.Br
}

// Song 统一歌曲模型，兼容 /api/v1/discovery/simiSong（artists/album）
// 与 /api/v3/song/detail（ar/al）两种字段风格。
type Song struct {
	ID       int64    `json:"id"`
	Name     string   `json:"name"`
	Alias    []string `json:"alias"`
	Duration int64    `json:"duration"`
	// Dt 是详情接口（/api/v3/song/detail）里的毫秒时长，与 duration 二选一出现。
	Dt int64 `json:"dt"`

	Artists []Artist `json:"artists"`
	Album   Album    `json:"album"`

	// 详情接口的短字段
	Ar []Artist `json:"ar"`
	Al *Album   `json:"al"`

	Fee             int     `json:"fee"`
	MVID            int64   `json:"mvid"`
	CommentThreadID string  `json:"commentThreadId"`
	Popularity      float64 `json:"popularity"`
	RecommendReason string  `json:"recommendReason"`

	HMusic  *AudioMeta `json:"hMusic"`
	MMusic  *AudioMeta `json:"mMusic"`
	LMusic  *AudioMeta `json:"lMusic"`
	BMusic  *AudioMeta `json:"bMusic"`
	SqMusic *AudioMeta `json:"sqMusic"`
	HrMusic *AudioMeta `json:"hrMusic"`

	// v3/song/detail 的短字段，与上面一一对应
	H  *AudioMeta `json:"h"`
	M  *AudioMeta `json:"m"`
	L  *AudioMeta `json:"l"`
	Sq *AudioMeta `json:"sq"`
	Hr *AudioMeta `json:"hr"`

	Privilege *Privilege `json:"privilege"`
}

// Privilege 版权与可播信息。
type Privilege struct {
	ID         int64  `json:"id"`
	Fee        int    `json:"fee"`
	Payed      int    `json:"payed"`
	St         int    `json:"st"`
	Pl         int64  `json:"pl"`
	Dl         int64  `json:"dl"`
	Sp         int    `json:"sp"`
	Cp         int    `json:"cp"`
	Subp       int    `json:"subp"`
	MaxBr      int64  `json:"maxbr"`
	Fl         int64  `json:"fl"`
	MaxBrLevel string `json:"maxBrLevel"`
	PlLevel    string `json:"plLevel"`
	DlLevel    string `json:"dlLevel"`
	FlLevel    string `json:"flLevel"`
}

// DurationMS 归一化毫秒时长：列表接口给 duration，详情接口给 dt。
func (s Song) DurationMS() int64 {
	if s.Duration > 0 {
		return s.Duration
	}
	return s.Dt
}

// BitrateBPS 取最高可用档码率；上游 music/detail 有时只给 size 不给 bitrate，
// 此时用 size 与时长折算，避免客户端拿到 0 无法显示码率。
func (s Song) BitrateBPS() int64 {
	hi := firstMeta(s.HMusic, s.H)
	if hi == nil || hi.Size <= 0 {
		return 0
	}
	if bps := hi.BPS(); bps > 0 {
		return int64(bps)
	}
	ms := s.DurationMS()
	if ms <= 0 {
		return 0
	}
	return hi.Size * 8 * 1000 / ms
}

// HighMeta 返回最高可用档（exhigh）的元信息，长/短字段任一存在即可。
func (s Song) HighMeta() *AudioMeta {
	return firstMeta(s.HMusic, s.H)
}

// firstMeta 取第一个非空档位（长字段优先，短字段兜底）。
func firstMeta(list ...*AudioMeta) *AudioMeta {
	for _, m := range list {
		if m != nil && m.Size > 0 {
			return m
		}
	}
	return nil
}

// ArtistsOf 归一化歌手列表：优先 artists，其次 ar。
func (s Song) ArtistsOf() []Artist {
	if len(s.Artists) > 0 {
		return s.Artists
	}
	return s.Ar
}

// AlbumOf 归一化专辑：优先 album，其次 al。
func (s Song) AlbumOf() *Album {
	if s.Album.ID != 0 || s.Album.Name != "" {
		a := s.Album
		return &a
	}
	return s.Al
}

// SingerNames 返回 "A/B" 形式歌手名。
func (s Song) SingerNames() string {
	as := s.ArtistsOf()
	if len(as) == 0 {
		return ""
	}
	out := make([]string, 0, len(as))
	for _, a := range as {
		if a.Name != "" {
			out = append(out, a.Name)
		}
	}
	return strings.Join(out, "/")
}

// Qualities 返回该曲可用的音质档位。
//
// 优先按各档 music 对象的体积判定；但每日推荐、相似歌曲这类列表接口
// 常把 hMusic/mMusic/lMusic 全置为 null（只有 privilege.maxbr），
// 此时回落到 privilege 的最大码率档位，避免 qualities 恒空。
func (s Song) Qualities() []string {
	var out []string
	if firstMeta(s.LMusic, s.L) != nil {
		out = append(out, "standard")
	}
	if firstMeta(s.MMusic, s.M) != nil {
		out = append(out, "higher")
	}
	if firstMeta(s.HMusic, s.H) != nil {
		out = append(out, "exhigh")
	}
	if firstMeta(s.SqMusic, s.Sq) != nil {
		out = append(out, "lossless")
	}
	if firstMeta(s.HrMusic, s.Hr) != nil {
		out = append(out, "hires")
	}
	if len(out) > 0 || s.Privilege == nil {
		return out
	}
	return qualitiesFromMaxBR(s.Privilege.MaxBr)
}

// qualitiesFromMaxBR 把 privilege.maxbr 映射成档位阶梯。
//
// 实测取值：128000 / 192000 / 320000 / 999000（无损）/ 1999000（Hi-Res）。
func qualitiesFromMaxBR(maxBR int64) []string {
	switch {
	case maxBR >= 1999000:
		return []string{"standard", "higher", "exhigh", "lossless", "hires"}
	case maxBR >= 999000:
		return []string{"standard", "higher", "exhigh", "lossless"}
	case maxBR >= 320000:
		return []string{"standard", "higher", "exhigh"}
	case maxBR >= 192000:
		return []string{"standard", "higher"}
	case maxBR >= 128000:
		return []string{"standard"}
	default:
		return nil
	}
}

// SimiSongResult 相似歌曲返回。
type SimiSongResult struct {
	Code  int    `json:"code"`
	Songs []Song `json:"songs"`
}

// RecommendReasons 每日推荐的推荐理由。
type RecommendReasons struct {
	SongID int64  `json:"songId"`
	Reason string `json:"reason"`
	Alg    string `json:"alg"`
}

// RecommendSongsData 每日推荐 data 段。
type RecommendSongsData struct {
	DailySongs       []Song             `json:"dailySongs"`
	OrderSongs       []Song             `json:"orderSongs"`
	FromCache        bool               `json:"fromCache"`
	RecommendReasons []RecommendReasons `json:"recommendReasons"`
}

// RecommendSongsResult 每日推荐返回。
type RecommendSongsResult struct {
	Code int                `json:"code"`
	Data RecommendSongsData `json:"data"`
}

// Block 推荐流中的一个卡片块。
type Block struct {
	BlockCode       string            `json:"blockCode"`
	ShowType        string            `json:"showType"`
	DislikeShowType int               `json:"dislikeShowType"`
	CanClose        bool              `json:"canClose"`
	ExtInfo         json.RawMessage   `json:"extInfo"`
	Creatives       []json.RawMessage `json:"creatives"`
	Action          string            `json:"action"`
	ActionType      string            `json:"actionType"`
	Title           string            `json:"title"`
}

// BlockFeedData 瀑布流 data 段。
type BlockFeedData struct {
	Cursor  string  `json:"cursor"`
	Blocks  []Block `json:"blocks"`
	HasMore bool    `json:"hasMore"`
}

// OldBlock 推荐流旧版（/api/personalized/block/old/v2）的卡片块。
//
// 实测字段：title / blockType / showType / blockId / resources / oldBlock / blockTitle。
// 关键点：真正的内容不在 resources（实测恒为空数组），而在 oldBlock 里，
// 且 oldBlock 的键名随 blockType 变化（blockType=20 -> result、301 -> newAlbum、
// 24 -> 等），因此 oldBlock 用 RawMessage 承载，由 ResourcesOf 动态取出条目。
type OldBlock struct {
	Title      string            `json:"title"`
	BlockType  int               `json:"blockType"`
	ShowType   int               `json:"showType"`
	BlockID    string            `json:"blockId"`
	BlockTitle json.RawMessage   `json:"blockTitle"`
	Resources  []json.RawMessage `json:"resources"`
	OldBlock   json.RawMessage   `json:"oldBlock"`
}

// ResourcesOf 从 oldBlock 中取出该卡片的内容条目。
//
// oldBlock 是对象，值为数组的键即为内容（如 result / newAlbum）；
// 值为对象或标量的键（如 digitalAlbumEntrance）跳过。
// 同时兼容 resources 非空的老版本响应。
func (b OldBlock) ResourcesOf() []json.RawMessage {
	if len(b.Resources) > 0 {
		return b.Resources
	}
	if len(b.OldBlock) == 0 {
		return nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b.OldBlock, &m); err != nil {
		return nil
	}
	var out []json.RawMessage
	for _, raw := range m {
		trimmed := strings.TrimSpace(string(raw))
		if !strings.HasPrefix(trimmed, "[") {
			continue
		}
		var arr []json.RawMessage
		if err := json.Unmarshal(raw, &arr); err != nil {
			continue
		}
		out = append(out, arr...)
	}
	return out
}

// Entry 是推荐流卡片里的一条内容（歌单/专辑/电台/歌曲等）的通用视图。
type Entry struct {
	ID         int64   `json:"id"`
	Type       int     `json:"type"`
	Name       string  `json:"name"`
	Copywriter string  `json:"copywriter"`
	PicURL     string  `json:"picUrl"`
	PlayCount  float64 `json:"playCount"`
	TrackCount int     `json:"trackCount"`
	ArtistName string  `json:"artistName"`
	Alg        string  `json:"alg"`
}

// OldFeedResult 旧版瀑布流返回（data 是数组）。
type OldFeedResult struct {
	Code int        `json:"code"`
	Data []OldBlock `json:"data"`
}

// FeedView 统一的推荐流返回视图，屏蔽 v2/old 两种外形差异。
type FeedView struct {
	Cursor  string     `json:"cursor,omitempty"`
	HasMore bool       `json:"has_more"`
	Total   int        `json:"total"`
	Blocks  []Block    `json:"blocks,omitempty"`
	Old     []OldBlock `json:"old_blocks,omitempty"`
}

// BlockFeedResult 个性化瀑布流返回。
type BlockFeedResult struct {
	Code int           `json:"code"`
	Data BlockFeedData `json:"data"`
}

// HomepageData 首页模块页 data 段。
type HomepageData struct {
	Cursor string  `json:"cursor"`
	Blocks []Block `json:"blocks"`
}

// HomepageResult 首页模块页返回。
type HomepageResult struct {
	Code int          `json:"code"`
	Data HomepageData `json:"data"`
}

// SongDetailResult /api/v3/song/detail 返回。
type SongDetailResult struct {
	Code  int    `json:"code"`
	Songs []Song `json:"songs"`
}

// MusicDetailData 单曲音频元信息 data 段。
type MusicDetailData struct {
	SongID int64      `json:"songId"`
	H      *AudioMeta `json:"h"`
	M      *AudioMeta `json:"m"`
	L      *AudioMeta `json:"l"`
	Sq     *AudioMeta `json:"sq"`
	Hr     *AudioMeta `json:"hr"`
}

// MusicDetailResult /api/song/music/detail/get 返回。
type MusicDetailResult struct {
	Data MusicDetailData `json:"data"`
	Code int             `json:"code"`
	Msg  string          `json:"msg"`
}

// WikiEntry 歌曲百科词条。
// 在客户端该能力是 H5 页面（/st/song/wiki），服务端不暴露独立 JSON 接口；
// 这里回落为页面地址 + 页面内嵌 blockCode/extInfo 约定。
type WikiEntry struct {
	SongID     string `json:"song_id"`
	PageURL    string `json:"page_url"`
	BlockCode  string `json:"block_code"`
	ExtInfoKey string `json:"ext_info_key"`
	// HTML 由调用方按 need_html 决定是否回填
	HTML      string `json:"html,omitempty"`
	HTTPBytes int    `json:"http_bytes,omitempty"`
}
