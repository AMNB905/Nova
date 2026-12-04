package qq

import (
	"fmt"
	"regexp"
	"strings"
)

// Song mirrors Model::song. Field order matches the PHP array so json output is
// byte-identical.
type Song struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Artist     string   `json:"artist"`
	Album      string   `json:"album"`
	AlbumID    string   `json:"album_id"`
	Duration   int      `json:"duration"`
	Size       int64    `json:"size"`
	Bitrate    int      `json:"bitrate"`
	Source     string   `json:"source"`
	URL        string   `json:"url"`
	Ext        string   `json:"ext"`
	Cover      string   `json:"cover"`
	CoverSmall string   `json:"cover_small"`
	Link       string   `json:"link"`
	Extra      maybeArr `json:"extra"`
	IsInvalid  bool     `json:"is_invalid"`
	IsVIP      bool     `json:"is_vip"`
}

func newSong() Song {
	return Song{Source: "qq", Extra: maybeArr{o: newOObj()}}
}

func (s Song) extraVal(key string) any {
	if s.Extra.o == nil {
		return nil
	}
	return s.Extra.o.get(key)
}

func (s Song) extraStr(key string) string { return jstr(s.extraVal(key)) }

var (
	reCoverT002R  = regexp.MustCompile(`T002R\d+x\d+`)
	reCoverSize   = regexp.MustCompile(`/\d+(\?|$)`)
	reTrackCount  = regexp.MustCompile(`(\d+)\s*首`)
	reHTTPPrefix  = regexp.MustCompile(`(?i)^https?://`)
	reHTTPLower   = regexp.MustCompile(`(?i)^http://`)
	reCoverPrefix = regexp.MustCompile(`(?i)^http://`)
)

func songCover(albumMid string) string {
	if albumMid == "" {
		return ""
	}
	return "https://y.gtimg.cn/music/photo_new/T002R1500x1500M000" + albumMid + ".jpg"
}

func sizedCover(albumMid string, size int) string {
	if albumMid == "" {
		return ""
	}
	return fmt.Sprintf("https://y.gtimg.cn/music/photo_new/T002R%dx%dM000%s.jpg", size, size, albumMid)
}

// upgradeCover mirrors QQPlaylist::upgradeCover.
func upgradeCover(cover string) string {
	if cover == "" {
		return ""
	}
	if strings.Contains(cover, "photo_new/T002R") {
		return reCoverT002R.ReplaceAllString(cover, "T002R1500x1500")
	}
	if strings.Contains(cover, "music_cover/") {
		return reCoverSize.ReplaceAllString(cover, "/1000$1")
	}
	return cover
}

// smallCover mirrors QQPlaylist::smallCover.
func smallCover(cover string) string {
	if cover == "" {
		return ""
	}
	if strings.Contains(cover, "photo_new/T002R") {
		return reCoverT002R.ReplaceAllString(cover, "T002R300x300")
	}
	if strings.Contains(cover, "music_cover/") {
		return reCoverSize.ReplaceAllString(cover, "/300$1")
	}
	return cover
}

func httpsURL(u string) string {
	return reHTTPLower.ReplaceAllString(u, "https://")
}

func normalizeCover(cover string) string {
	cover = strings.TrimSpace(cover)
	if cover == "" {
		return ""
	}
	if strings.HasPrefix(cover, "//") {
		cover = "https:" + cover
	}
	if strings.HasPrefix(cover, "http://") {
		cover = "https://" + cover[7:]
	}
	return upgradeCover(cover)
}

// pickQuality mirrors QQMusic::pickQuality.
func pickQuality(sizeFlac, size320, size128, interval int64) (int64, int) {
	fileSize := size128
	bitrate := 128
	if sizeFlac > 0 {
		fileSize = sizeFlac
		if interval > 0 {
			bitrate = int(float64(fileSize) * 8 / 1000 / float64(interval))
		} else {
			bitrate = 800
		}
	} else if size320 > 0 {
		fileSize = size320
		bitrate = 320
	}
	return fileSize, bitrate
}

func extractTrackCount(subtitle string) int {
	if m := reTrackCount.FindStringSubmatch(subtitle); m != nil {
		return int(phpLeadingInt(m[1]))
	}
	return 0
}
