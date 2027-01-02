package qs

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"

	"ammusic/internal/httpx"
)

// searchArtists 先用关键词搜曲目，再从曲目的 artists[] 聚合出去重歌手。
// 汽水没有公开的 PC 歌手搜索接口，曲目里带出的歌手 id/名字/头像是当前可稳定获取的来源。
func (c *client) searchArtists(ctx context.Context, keyword string, offset, limit int) ([]map[string]any, int, error) {
	kw := strings.ToLower(strings.TrimSpace(keyword))
	if kw == "" {
		return []map[string]any{}, 0, nil
	}
	tracks, err := c.searchRawTracks(ctx, keyword, 60)
	if err != nil {
		return nil, 0, err
	}
	type agg struct {
		artist qsArtist
		score  int
		count  int
	}
	byID := map[string]*agg{}
	order := make([]string, 0)
	for _, t := range tracks {
		for _, a := range qsArtistsOf(t) {
			if a.ID == "" || a.Name == "" {
				continue
			}
			name := strings.ToLower(a.Name)
			score := 0
			switch {
			case name == kw:
				score = 4
			case strings.HasPrefix(name, kw):
				score = 3
			case strings.Contains(name, kw):
				score = 2
			default:
				continue
			}
			if cur, ok := byID[a.ID]; ok {
				cur.count++
				if score > cur.score {
					cur.score = score
				}
				if cur.artist.Avatar == "" && a.Avatar != "" {
					cur.artist.Avatar = a.Avatar
				}
				if cur.artist.Name == "" && a.Name != "" {
					cur.artist.Name = a.Name
				}
				continue
			}
			byID[a.ID] = &agg{artist: a, score: score, count: 1}
			order = append(order, a.ID)
		}
	}
	list := make([]*agg, 0, len(order))
	for _, id := range order {
		list = append(list, byID[id])
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].score != list[j].score {
			return list[i].score > list[j].score
		}
		if list[i].count != list[j].count {
			return list[i].count > list[j].count
		}
		return list[i].artist.Name < list[j].artist.Name
	})
	total := len(list)
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 {
		limit = 20
	}
	if offset >= total {
		return []map[string]any{}, total, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	items := make([]map[string]any, 0, end-offset)
	for _, a := range list[offset:end] {
		items = append(items, map[string]any{
			"id":       a.artist.ID,
			"name":     a.artist.Name,
			"avatar":   a.artist.Avatar,
			"cover":    a.artist.Avatar,
			"brief":    "",
			"platform": "qishui",
		})
	}
	return items, total, nil
}

type qsArtistCatalog struct {
	artist qsArtist
	tracks []map[string]any
	albums []qsAlbum
}

func (c *client) loadArtistCatalog(ctx context.Context, artistID, name string) (qsArtistCatalog, error) {
	artistID = strings.TrimSpace(artistID)
	name = strings.TrimSpace(name)
	if artistID == "" && name == "" {
		return qsArtistCatalog{}, errors.New("缺少歌手 id 或名字")
	}
	keyword := name
	if keyword == "" {
		keyword = artistID
	}
	tracks, err := c.searchRawTracks(ctx, keyword, 60)
	if err != nil {
		return qsArtistCatalog{}, err
	}
	cat := qsArtistCatalog{artist: qsArtist{ID: artistID, Name: name}}
	seenTrack := map[string]bool{}
	for _, t := range tracks {
		matched := false
		for _, a := range qsArtistsOf(t) {
			if artistID != "" && a.ID == artistID {
				matched = true
				if cat.artist.Name == "" {
					cat.artist.Name = a.Name
				}
			} else if artistID == "" && name != "" && a.Name == name {
				matched = true
				if cat.artist.ID == "" {
					cat.artist.ID = a.ID
				}
			}
			if a.Avatar != "" && cat.artist.Avatar == "" {
				if a.ID == artistID || (artistID == "" && a.Name == name) {
					cat.artist.Avatar = a.Avatar
				}
			}
		}
		if !matched {
			continue
		}
		id := jsonValueString(t["id"])
		if id == "" || seenTrack[id] {
			continue
		}
		seenTrack[id] = true
		cat.tracks = append(cat.tracks, t)
	}
	if cat.artist.Name == "" {
		cat.artist.Name = "未知歌手"
	}
	// 聚合专辑：保持曲目顺序，按专辑 id 去重。
	seenAlbum := map[string]bool{}
	for _, t := range cat.tracks {
		al := qsAlbumOf(t)
		if al.ID == "" || al.Name == "" || seenAlbum[al.ID] {
			continue
		}
		seenAlbum[al.ID] = true
		cat.albums = append(cat.albums, al)
	}
	return cat, nil
}

func qsSingerJSON(a qsArtist, songCount, albumCount int) map[string]any {
	out := map[string]any{
		"id":     a.ID,
		"name":   a.Name,
		"avatar": a.Avatar,
		"cover":  a.Avatar,
		"brief":  "",
	}
	if songCount > 0 {
		out["song_count"] = songCount
	}
	if albumCount > 0 {
		out["album_count"] = albumCount
	}
	return out
}

func (c *client) artistPage(ctx context.Context, artistID, name string, songsLimit, albumsLimit int) (map[string]any, error) {
	cat, err := c.loadArtistCatalog(ctx, artistID, name)
	if err != nil {
		return nil, err
	}
	if songsLimit <= 0 {
		songsLimit = 30
	}
	if albumsLimit <= 0 {
		albumsLimit = 20
	}
	songs := make([]trackItem, 0, len(cat.tracks))
	for _, t := range cat.tracks {
		songs = append(songs, c.toTrack(t))
	}
	if len(songs) > songsLimit {
		songs = songs[:songsLimit]
	}
	albums := make([]map[string]any, 0, len(cat.albums))
	for _, al := range cat.albums {
		if len(albums) >= albumsLimit {
			break
		}
		albums = append(albums, map[string]any{
			"id":           al.ID,
			"name":         al.Name,
			"cover":        al.Cover,
			"publish_date": qsPublishDate(al.ReleaseDate),
		})
	}
	return map[string]any{
		"singer":       qsSingerJSON(cat.artist, len(cat.tracks), len(cat.albums)),
		"songs":        songs,
		"albums":       albums,
		"songs_total":  len(cat.tracks),
		"albums_total": len(cat.albums),
	}, nil
}

func (c *client) artistSongs(ctx context.Context, artistID, name string, offset, limit int) (map[string]any, error) {
	cat, err := c.loadArtistCatalog(ctx, artistID, name)
	if err != nil {
		return nil, err
	}
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 {
		limit = 30
	}
	total := len(cat.tracks)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	items := make([]trackItem, 0, end-offset)
	for _, t := range cat.tracks[offset:end] {
		items = append(items, c.toTrack(t))
	}
	return map[string]any{
		"items":    items,
		"total":    total,
		"has_more": end < total,
	}, nil
}

func (c *client) artistAlbums(ctx context.Context, artistID, name string, offset, limit int) (map[string]any, error) {
	cat, err := c.loadArtistCatalog(ctx, artistID, name)
	if err != nil {
		return nil, err
	}
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 {
		limit = 20
	}
	total := len(cat.albums)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	items := make([]map[string]any, 0, end-offset)
	for _, al := range cat.albums[offset:end] {
		items = append(items, map[string]any{
			"id":           al.ID,
			"name":         al.Name,
			"cover":        al.Cover,
			"publish_date": qsPublishDate(al.ReleaseDate),
		})
	}
	return map[string]any{
		"items":    items,
		"total":    total,
		"has_more": end < total,
	}, nil
}

func (c *client) handleArtistSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.Fail(w, http.StatusMethodNotAllowed, "GET only")
		return
	}
	q := r.URL.Query()
	keyword := strings.TrimSpace(firstNonEmptyQ(q.Get("keyword"), q.Get("q"), q.Get("name")))
	if keyword == "" {
		httpx.Fail(w, http.StatusBadRequest, "缺少 keyword")
		return
	}
	offset := qsQueryInt(q.Get("offset"), 0, 0, 10000)
	limit := qsQueryInt(q.Get("limit"), 20, 1, 50)
	items, total, err := c.searchArtists(r.Context(), keyword, offset, limit)
	if err != nil {
		httpx.Fail(w, http.StatusBadGateway, "歌手搜索失败")
		return
	}
	httpx.OK0(w, map[string]any{
		"items":    items,
		"total":    total,
		"has_more": offset+len(items) < total,
	})
}

func (c *client) handleArtistPage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.Fail(w, http.StatusMethodNotAllowed, "GET only")
		return
	}
	q := r.URL.Query()
	id := strings.TrimSpace(firstNonEmptyQ(q.Get("id"), q.Get("artist_id")))
	name := strings.TrimSpace(firstNonEmptyQ(q.Get("name"), q.Get("artist_name")))
	if id == "" && name == "" {
		httpx.Fail(w, http.StatusBadRequest, "缺少歌手 id 或 name")
		return
	}
	data, err := c.artistPage(
		r.Context(), id, name,
		qsQueryInt(q.Get("songs"), 30, 1, 200),
		qsQueryInt(q.Get("albums"), 20, 1, 200),
	)
	if err != nil {
		httpx.Fail(w, http.StatusBadGateway, "歌手信息获取失败")
		return
	}
	httpx.OK0(w, data)
}

func (c *client) handleArtistSongs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.Fail(w, http.StatusMethodNotAllowed, "GET only")
		return
	}
	q := r.URL.Query()
	id := strings.TrimSpace(firstNonEmptyQ(q.Get("id"), q.Get("artist_id")))
	name := strings.TrimSpace(firstNonEmptyQ(q.Get("name"), q.Get("artist_name")))
	if id == "" && name == "" {
		httpx.Fail(w, http.StatusBadRequest, "缺少歌手 id 或 name")
		return
	}
	data, err := c.artistSongs(
		r.Context(), id, name,
		qsQueryInt(q.Get("offset"), 0, 0, 100000),
		qsQueryInt(q.Get("limit"), 30, 1, 100),
	)
	if err != nil {
		httpx.Fail(w, http.StatusBadGateway, "歌手歌曲获取失败")
		return
	}
	httpx.OK0(w, data)
}

func (c *client) handleArtistAlbums(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.Fail(w, http.StatusMethodNotAllowed, "GET only")
		return
	}
	q := r.URL.Query()
	id := strings.TrimSpace(firstNonEmptyQ(q.Get("id"), q.Get("artist_id")))
	name := strings.TrimSpace(firstNonEmptyQ(q.Get("name"), q.Get("artist_name")))
	if id == "" && name == "" {
		httpx.Fail(w, http.StatusBadRequest, "缺少歌手 id 或 name")
		return
	}
	data, err := c.artistAlbums(
		r.Context(), id, name,
		qsQueryInt(q.Get("offset"), 0, 0, 100000),
		qsQueryInt(q.Get("limit"), 20, 1, 100),
	)
	if err != nil {
		httpx.Fail(w, http.StatusBadGateway, "歌手专辑获取失败")
		return
	}
	httpx.OK0(w, data)
}

func firstNonEmptyQ(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func qsQueryInt(raw string, def, lo, hi int) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def
	}
	n := 0
	for _, r := range raw {
		if r < '0' || r > '9' {
			return def
		}
		n = n*10 + int(r-'0')
		if n > hi {
			return hi
		}
	}
	if n < lo {
		return lo
	}
	return n
}
