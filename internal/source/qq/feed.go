package qq

import (
	"strings"
	"time"

	"ammusic/internal/httpx"
	"ammusic/internal/recofeed"

	"context"
	"encoding/json"
	"net/http"
)

// ---------------------------------------------------------------------------
// /qq/api/feed —— QQ 音乐刷歌推荐流（无限推荐流 + legacy vkey 可播过滤）
// ---------------------------------------------------------------------------
//
// 上游 GetRecommendAppendSongs 按页给推荐曲目，但只有约 14–20% 是免费可播的
// （pay.pay_play==0），其余是 VIP/无版权。服务端逐页翻取候选 → 预筛免费曲 →
// 批量走 legacy vkey（文件名用 file.media_mid）复核能否真的拿到 purl，只把
// 确认可播的曲目交给 App。next_session 是下一次继续翻的页码（从 1 起）。

const (
	qqFeedMaxPages      = 5
	qqFeedPageNum       = 12
	qqFeedCandidateCap  = 30
	qqFeedRequestBudget = 25 * time.Second
)

type qqFeedCandidate struct {
	track    discoverTrack
	mediaMid string
}

func (s *server) handleFeed(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.Fail(w, 405, "GET only")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), qqFeedRequestBudget)
	defer cancel()
	cookieStr := s.cookieText(ctx)
	limit := recofeed.ParseLimit(r, 6, 12)
	session := recofeed.ParseSession(r)
	played := recofeed.ParsePlayed(httpx.Q(r, "played"))

	page := session - 1
	if page < 0 {
		page = 0
	}
	seen := make(map[string]struct{}, len(played)+64)
	for id := range played {
		seen[id] = struct{}{}
	}
	wantCandidates := limit
	if wantCandidates < 8 {
		wantCandidates = 8
	}
	if wantCandidates > qqFeedCandidateCap {
		wantCandidates = qqFeedCandidateCap
	}

	candidates := make([]qqFeedCandidate, 0, wantCandidates+4)
	var lastErr error
	for scanned := 0; scanned < qqFeedMaxPages && len(candidates) < wantCandidates; scanned++ {
		tracks, err := s.recommendAppendTracks(ctx, cookieStr, page)
		if err != nil {
			lastErr = err
			break
		}
		page++
		if len(tracks) == 0 {
			break
		}
		for _, t := range tracks {
			mid := strings.TrimSpace(t.Mid)
			if mid == "" {
				continue
			}
			if _, dup := seen[mid]; dup {
				continue
			}
			seen[mid] = struct{}{}
			mediaMid := strings.TrimSpace(t.File.MediaMid)
			if mediaMid != "" {
				s.rememberMediaMid(mid, mediaMid)
			}
			if !t.freePlay() {
				continue
			}
			candidates = append(candidates, qqFeedCandidate{track: t, mediaMid: mediaMid})
			if len(candidates) >= qqFeedCandidateCap {
				break
			}
		}
	}

	nextSession := page + 1
	if len(candidates) == 0 {
		if lastErr != nil {
			httpx.Fail(w, http.StatusBadGateway, "QQ 推荐流失败："+lastErr.Error())
			return
		}
		httpx.OK0(w, recofeed.Response("qq", []recofeed.Track{}, session, nextSession))
		return
	}

	// 批量 legacy vkey 复核：只回真正拿得到 purl 的歌，App 点开就能播。
	uin := normalizeQQUIN(cookieStr)
	pairs := make([]legacyVkeyPair, 0, len(candidates))
	for _, c := range candidates {
		mm := c.mediaMid
		if mm == "" {
			mm = c.track.Mid
		}
		pairs = append(pairs, legacyVkeyPair{Mid: c.track.Mid, Filename: "M500" + mm + ".mp3"})
	}
	res, err := s.legacyVkeyMulti(ctx, cookieStr, uin, randomDigits(), pairs)
	if err != nil {
		httpx.Fail(w, http.StatusBadGateway, "QQ 推荐流可播校验失败："+err.Error())
		return
	}

	tracks := make([]recofeed.Track, 0, limit)
	for i, c := range candidates {
		if len(tracks) >= limit {
			break
		}
		if i >= len(res) || res[i].URL == "" || res[i].Result != 0 {
			continue
		}
		t := c.track
		name := strings.TrimSpace(t.Name)
		if name == "" {
			name = strings.TrimSpace(t.Title)
		}
		names := make([]string, 0, len(t.Singer))
		for _, x := range t.Singer {
			if n := strings.TrimSpace(x.Name); n != "" {
				names = append(names, n)
			}
		}
		extra := map[string]any{"song_id": itoa64(t.ID)}
		if c.mediaMid != "" {
			extra["media_mid"] = c.mediaMid
		}
		tracks = append(tracks, recofeed.Track{
			ID:         t.Mid,
			Name:       name,
			Artist:     strings.Join(names, "、"),
			Album:      t.Album.Name,
			DurationMS: int64(t.Interval) * 1000,
			Cover:      smallCover(songCover(t.Album.Mid)),
			Extra:      extra,
		})
	}
	httpx.OK0(w, recofeed.Response("qq", tracks, session, nextSession))
}

// recommendAppendTracks 取一页 GetRecommendAppendSongs 的原始曲目（保留 pay / file.media_mid）。
func (s *server) recommendAppendTracks(ctx context.Context, cookieStr string, page int) ([]discoverTrack, error) {
	data, err := s.discoverCall(ctx, cookieStr, moduleQQRecommendEntrance, methodQQRecommendAppend, map[string]any{
		"Page":          page,
		"ReqType":       1,
		"EntranceSongs": []string{},
		"NeedNum":       qqFeedPageNum,
	})
	if err != nil {
		return nil, err
	}
	var d struct {
		VecSongs []struct {
			Track discoverTrack `json:"Track"`
		} `json:"VecSongs"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return nil, err
	}
	out := make([]discoverTrack, 0, len(d.VecSongs))
	for _, x := range d.VecSongs {
		if strings.TrimSpace(x.Track.Mid) != "" {
			out = append(out, x.Track)
		}
	}
	return out, nil
}
