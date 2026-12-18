package kg

import (
	"crypto/rsa"
	"strings"
)

// Edition is one of the two Kugou account protocols that share the same music
// source and song identities. The cookie field song_kugou_edition selects it;
// Concept is the default.
type Edition struct {
	StoredValue         string `json:"storedValue"`
	DisplayName         string `json:"displayName"`
	AppID               string `json:"appId"`
	ClientVersion       string `json:"clientVersion"`
	AndroidSalt         string `json:"-"`
	PlaybackKeySalt     string `json:"-"`
	PlaybackPage        string `json:"-"`
	PlaybackParentPages string `json:"-"`
	PlaybackPid         string `json:"-"`
	DeviceRsaModulus    string `json:"-"`
	devicePublicKey     *rsa.PublicKey
}

var (
	// Concept is 酷狗概念版 (appId 3116).
	Concept = Edition{
		StoredValue:         "concept",
		DisplayName:         "酷狗概念版",
		AppID:               "3116",
		ClientVersion:       "11440",
		AndroidSalt:         "LnT6xpN3khm36zse0QzvmgTZ3waWdRSA",
		PlaybackKeySalt:     "185672dd44712f60bb1736df5a377e82",
		PlaybackPage:        "967177915",
		PlaybackParentPages: "356753938,823673182,967485191",
		PlaybackPid:         "411",
		DeviceRsaModulus:    "c40a2d0da76511f3bb1cc2bbd3afbd8bea83b4d6b05b6c13eb8920c53f1af7679b32ba0d0edb843240ef1b836efed3ee240734c14c1399fd6594d16af22f52525d14d72e0155c6dcc8638d4f7bb94f3a0b1f4c29f991972f2a160a25eb0a9e724336be7f69bbd319ffab1c6dd8470b021dc434f3faba89f4a2a01b33bdbdd08b",
	}
	// Standard is 酷狗音乐 (appId 1005).
	Standard = Edition{
		StoredValue:         "standard",
		DisplayName:         "酷狗音乐",
		AppID:               "1005",
		ClientVersion:       "20489",
		AndroidSalt:         "OIlwieks28dk2k092lksi2UIkp",
		PlaybackKeySalt:     "57ae12eb6890223e355ccfcb74edf70d",
		PlaybackPage:        "151369488",
		PlaybackParentPages: "463467626,350369493,788954147",
		PlaybackPid:         "2",
		DeviceRsaModulus:    "c8006ed03842d2628209bd314984ca5ed6cfe06e30c95f9d4704d9c49791d7a935ba950ecb0bc8ebf5f5994f0bac927a7eb151b3c1de343303fa539c83136eccfd7d7e511e2dbce18eaa9f784c9b50d443e75865979e0a5e216e46c684066a8d6b998580bbaa22d73f5790286bb14742e83244e44db6d707ffe162c5c7002d45",
	}
	editions = []Edition{Concept, Standard}
)

const cookieKeyEdition = "song_kugou_edition"

func editionFromStored(value string) Edition {
	v := strings.TrimSpace(value)
	for _, e := range editions {
		if e.StoredValue == v {
			return e
		}
	}
	return Concept
}

func editionFromCookie(cookie string) Edition {
	for _, field := range strings.Split(cookie, ";") {
		field = strings.TrimSpace(field)
		if strings.HasPrefix(field, cookieKeyEdition+"=") {
			return editionFromStored(strings.TrimPrefix(field, cookieKeyEdition+"="))
		}
	}
	return Concept
}

// Quality mirrors the playback quality levels supported by Kugou.
type Quality string

const (
	QualitySky      Quality = "SKY"
	QualityJYMaster Quality = "JYMASTER"
	QualityVivid    Quality = "VIVID"
	QualityJYEffect Quality = "JYEFFECT"
	QualityNAC      Quality = "NAC"
	QualityHiRes    Quality = "HI_RES"
	QualityLossless Quality = "LOSSLESS"
	QualityHigh     Quality = "HIGH"
	QualityStandard Quality = "STANDARD"
)

func qualityRank(q Quality) int {
	switch q {
	case QualitySky:
		return 9
	case QualityJYMaster:
		return 8
	case QualityVivid:
		return 7
	case QualityJYEffect:
		return 6
	case QualityNAC:
		return 5
	case QualityHiRes:
		return 4
	case QualityLossless:
		return 3
	case QualityHigh:
		return 2
	default:
		return 1
	}
}

func (q Quality) nominalBitrate() int64 {
	switch q {
	case QualitySky, QualityJYMaster, QualityVivid, QualityJYEffect, QualityHiRes:
		return 1_999_000
	case QualityNAC:
		return 999_000
	case QualityLossless:
		return 1_411_000
	case QualityHigh:
		return 320_000
	default:
		return 128_000
	}
}

func qualityFromStored(value string) (Quality, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "sky", "surround", "surround_audio", "immersive":
		return QualitySky, true
	case "jymaster", "master", "studio", "svip", "ai00":
		return QualityJYMaster, true
	case "vivid", "audio_vivid", "audio-vivid":
		return QualityVivid, true
	case "jyeffect", "spatial", "spatial_audio":
		return QualityJYEffect, true
	case "nac", "tl01":
		return QualityNAC, true
	case "hi_res", "hires", "hi-res", "highres", "highest", "rs01":
		return QualityHiRes, true
	case "lossless", "flac", "sq":
		return QualityLossless, true
	case "high", "exhigh", "320", "320k", "hq":
		return QualityHigh, true
	case "standard", "normal", "higher", "192", "192k", "128", "128k", "std":
		return QualityStandard, true
	}
	for _, q := range []Quality{QualitySky, QualityJYMaster, QualityVivid, QualityJYEffect, QualityNAC, QualityHiRes, QualityLossless, QualityHigh, QualityStandard} {
		if strings.EqualFold(string(q), strings.TrimSpace(value)) {
			return q, true
		}
	}
	return "", false
}

// parseRequestedQuality defaults to LOSSLESS (Kugou's default quality).
func parseRequestedQuality(value string) (Quality, bool) {
	if strings.TrimSpace(value) == "" {
		return QualityLossless, true
	}
	return qualityFromStored(value)
}

func normalizeQualityForKugou(q Quality) Quality {
	if q == QualityJYEffect || q == QualityNAC {
		return QualityHiRes
	}
	return q
}

var kugouQualityOrder = []Quality{
	QualityJYMaster, QualityVivid, QualitySky, QualityHiRes, QualityLossless, QualityHigh, QualityStandard,
}

// playbackQualityFallbackChain mirrors playbackQualityFallbackChain(KUGOU, requested).
func kugouFallbackChain(requested Quality) []Quality {
	normalized := normalizeQualityForKugou(requested)
	start := 0
	for i, q := range kugouQualityOrder {
		if q == normalized {
			start = i
			break
		}
	}
	out := make([]Quality, 0, len(kugouQualityOrder)-start)
	out = append(out, kugouQualityOrder[start:]...)
	return out
}

func qualityShortLabel(q Quality) string {
	switch normalizeQualityForKugou(q) {
	case QualityJYMaster:
		return "母带"
	case QualityVivid:
		return "超清"
	case QualitySky:
		return "全景"
	case QualityHiRes:
		return "Hi-Res"
	case QualityLossless:
		return "SQ"
	case QualityHigh:
		return "HQ"
	case QualityStandard:
		return "STD"
	default:
		return "Hi-Res"
	}
}

// ArtistRef is a structured Kugou singer reference.
type ArtistRef struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	ArtworkURL string   `json:"artworkUrl,omitempty"`
	SongCount  *int     `json:"songCount,omitempty"`
	AlbumCount *int     `json:"albumCount,omitempty"`
	Aliases    []string `json:"aliases,omitempty"`
}

// AlbumRef is a structured Kugou album reference.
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

// Song is the ported Kugou track model (the same shape the Songguo client kept
// per song: numeric id, media hash and a flat platform data bag of quality
// hashes and identifiers).
type Song struct {
	ID             string            `json:"id"`
	Title          string            `json:"title"`
	Artist         string            `json:"artist"`
	Album          string            `json:"album"`
	AlbumID        string            `json:"albumId,omitempty"`
	DurationMs     int64             `json:"durationMs"`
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

// Track is the resolved playback payload returned by /api/link.
type Track struct {
	URL                  string `json:"url,omitempty"`
	Song                 Song   `json:"song"`
	ArtworkURL           string `json:"artworkUrl,omitempty"`
	DurationMs           int64  `json:"durationMs"`
	IsTrial              bool   `json:"isTrial"`
	RequestedQuality     string `json:"requestedQuality,omitempty"`
	ResolvedQuality      string `json:"resolvedQuality,omitempty"`
	ResolvedQualityLabel string `json:"resolvedQualityLabel,omitempty"`
	Bitrate              int64  `json:"bitrate"`
	Endpoint             string `json:"endpoint,omitempty"`
	Message              string `json:"message,omitempty"`
	VIPRequired          bool   `json:"vipRequired,omitempty"`
}

// SearchResult is the common paginated result envelope.
type SearchResult[T any] struct {
	Items      []T    `json:"items"`
	NextOffset *int   `json:"nextOffset,omitempty"`
	Total      *int64 `json:"total,omitempty"`
}

// Playlist is a Kugou cloud list or public special playlist.
type Playlist struct {
	ID           string            `json:"id"`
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

// PlaylistDetail is a playlist with its tracks.
type PlaylistDetail struct {
	Playlist
	Songs       []Song `json:"songs"`
	Unavailable int    `json:"unavailableTrackCount,omitempty"`
}

// ArtistDetail is an artist profile with its cleaned intro.
type ArtistDetail struct {
	Artist ArtistRef `json:"artist"`
	Intro  string    `json:"intro,omitempty"`
}

// AlbumDetail is an album profile with its songs.
type AlbumDetail struct {
	Album AlbumRef           `json:"album"`
	Songs SearchResult[Song] `json:"songs"`
	Intro string             `json:"intro,omitempty"`
}

// Lyrics is the KRC/LRC payload.
type Lyrics struct {
	OriginalLrc      string `json:"originalLrc"`
	TranslationLrc   string `json:"translationLrc,omitempty"`
	WordTimedLyrics  string `json:"wordTimedLyrics,omitempty"`
	WordTimingFormat string `json:"wordTimingFormat,omitempty"`
}

// Session is the derived account state.
type Session struct {
	LoggedIn  bool   `json:"loggedIn"`
	UserID    string `json:"userId,omitempty"`
	Nickname  string `json:"nickname,omitempty"`
	AvatarURL string `json:"avatarUrl,omitempty"`
	Edition   string `json:"edition"`
	VIPType   int    `json:"vipType"`
	VIPKnown  bool   `json:"vipKnown"`
	Message   string `json:"message,omitempty"`
}

// CommentUser / CommentImage / Comment mirror the client comment model.
type CommentUser struct {
	ID        int64  `json:"id"`
	Nickname  string `json:"nickname"`
	AvatarURL string `json:"avatarUrl,omitempty"`
}

type CommentImage struct {
	URL    string `json:"url"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
}

type CommentTarget struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

type Comment struct {
	ID         int64          `json:"id"`
	Content    string         `json:"content"`
	User       CommentUser    `json:"user"`
	LikedCount int64          `json:"likedCount"`
	Liked      bool           `json:"liked"`
	TimeMs     int64          `json:"time"`
	Location   string         `json:"location,omitempty"`
	ReplyCount int64          `json:"replyCount"`
	Images     []CommentImage `json:"images,omitempty"`
	ThreadID   string         `json:"threadId,omitempty"`
	Target     *CommentTarget `json:"target,omitempty"`
	IsReply    bool           `json:"isReply,omitempty"`
}

type CommentsPage struct {
	Entries []Comment      `json:"entries"`
	Total   int64          `json:"total"`
	HasMore bool           `json:"hasMore"`
	Target  *CommentTarget `json:"target,omitempty"`
}

type CommentFloor struct {
	Replies []Comment `json:"replies"`
	Total   int64     `json:"total"`
	HasMore bool      `json:"hasMore"`
}
