package netease

// 接口路径常量。全部来自 APK 反编译（dex 字符串池）与 WebView 资源，
// 证据见 C:\bodyde\idx\apipaths.txt 与 C:\bodyde\idx\all.txt。
const (
	// PathSimiSong 相似歌曲。APK 内 classes20/classes5 的路径常量。
	PathSimiSong = "/api/v1/discovery/simiSong"
	// PathSimiSongAlt 旧版本路径，dp 校验放行后与 v1 等价。
	PathSimiSongAlt = "/api/discovery/simiSong"
	// PathSimiPlaylist 相似歌单
	PathSimiPlaylist = "/api/discovery/simiPlaylist"
	// PathSimiUser 相似用户
	PathSimiUser = "/api/discovery/simiUser"

	// PathRecommendSongs 每日推荐歌曲（/api/v3/discovery/recommend/songs）
	PathRecommendSongs = "/api/v3/discovery/recommend/songs"
	// PathRecommendSongsHistory 最近推荐历史
	PathRecommendSongsHistory = "/api/discovery/recommend/songs/history/recent"
	// PathPersonalizedBlockFeed 个性化瀑布流 v2。实测裸 GET 返回 code=400 参数错误
	// （需要 weapi 加密体），因此默认走 PathPersonalizedBlockOld。
	PathPersonalizedBlockFeed = "/api/personalized/block/feed/v2"
	// PathPersonalizedBlockOld 旧版瀑布流（明文可用，实测 200，data 为数组）
	PathPersonalizedBlockOld = "/api/personalized/block/old/v2"
	// PathHomepageBlockPage 首页模块页（推荐流的服务端编排入口）
	PathHomepageBlockPage = "/api/homepage/block/page"
	// PathHomepageDailySongList 首页每日歌曲列表
	PathHomepageDailySongList = "/api/homepage/category/daily/song/list"
	// PathYunbeiRcmdSong 云贝推荐歌曲
	PathYunbeiRcmdSong = "/api/yunbei/rcmd/song/get"

	// PathSongDetailV3 批量歌曲详情
	PathSongDetailV3 = "/api/v3/song/detail"
	// PathSongMusicDetail 单曲音频元信息（含各音质体积）
	PathSongMusicDetail = "/api/song/music/detail/get"
	// PathSongMusicBatchDetail 批量音频元信息
	PathSongMusicBatchDetail = "/api/song/music/batch/detail/get"
	// PathSongLyric 歌词
	PathSongLyric = "/api/song/lyric"
	// PathSongLyricV1 歌词 v1（含逐字/翻译）
	PathSongLyricV1 = "/api/song/lyric/v1"
	// PathSongEnhancePlayerURL 取播放地址（需登录）
	PathSongEnhancePlayerURL = "/api/song/enhance/player/url/v1"
	// PathSongEnhancePrivilege 版权/权限
	PathSongEnhancePrivilege = "/api/song/enhance/privilege"
	// PathSongTypeDetail 曲风标签
	PathSongTypeDetail = "/api/song/type/detail/get"

	// PathSearchSongList 搜索歌曲（分页）。实测裸参数返回 HTTP 400，需 weapi 加密，
	// 因此保留常量仅作参考，实际走 PathSearchGet。
	PathSearchSongList = "/api/search/song/list/page"
	// PathSearchGet 综合搜索（明文可用，实测 200）。s=关键词 type=1 单曲。
	PathSearchGet = "/api/v1/search/get"
	// PathSearchGetAlt 同上一路径的旧写法。
	PathSearchGetAlt = "/api/search/get"

	// PathWikiPage 歌曲百科 H5 页面（React SPA 外壳）
	PathWikiPage = "/st/song/wiki"
)

// WikiPageURL 返回歌曲百科 H5 的完整地址。
// 该页由 st.music.163.com 承载，通过 songId 定位词条；
// 页面本身是 SPA，数据由内嵌 encrypt-fetch 走 /weapi 拉取。
func WikiPageURL(songID string) string {
	return "https://st.music.163.com" + PathWikiPage + "?songId=" + songID
}

// WikiExtInfoKey 是播放页“歌曲百科”入口在 extInfo 中使用的键名。
// 点击后客户端由 utils/ml.f() 把 wikiExtInfo 拼到 baikeUrl 上。
const WikiExtInfoKey = "wikiExtInfo"

// WikiBlockCode 百科卡片的 blockCode（来自 dex 字符串池）。
const WikiBlockCode = "wikiBlockCode"
