package bd

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	bdPlaylistPageSize       = 100
	bdPlaylistMaxPages       = 100
	bdPlaylistParallelFactor = 4
)

type playlistRowsPage struct {
	Rows   []obj
	RawIDs []string
	Total  *int64
}

func normalizePlaylistTotal(total *int64) *int64 {
	if total != nil && *total > 0 {
		return total
	}
	return nil
}

func playlistRowIDs(rows []obj) []string {
	out := make([]string, len(rows))
	for i, row := range rows {
		id := rawIDText(row, "id", "musicId", "music_id", "rid", "audioId", "songId", "playListId", "playlistId")
		if id == "" {
			out[i] = fmt.Sprintf("index:%d", i)
		} else {
			out[i] = id
		}
	}
	return out
}

func playlistIDsEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// shouldContinueBodianPlaylistPagination mirrors Songguo's pagination guard.
// pageNum is 1-based, totalCount is treated as unknown when nil or non-positive.
func shouldContinueBodianPlaylistPagination(pageNum, pageSize, rawBatchSize int, totalCount *int64, previousPageIDs, currentPageIDs []string, maxPages int) bool {
	if pageNum >= maxPages {
		return false
	}
	if rawBatchSize <= 0 {
		return false
	}
	reported := normalizePlaylistTotal(totalCount)
	if reported != nil {
		return pageNum*pageSize < int(*reported)
	}
	if len(previousPageIDs) > 0 && playlistIDsEqual(previousPageIDs, currentPageIDs) {
		return false
	}
	return rawBatchSize >= pageSize
}

func uniqueSources(values ...int) []int {
	out := make([]int, 0, len(values))
	seen := map[int]bool{}
	for _, v := range values {
		if v <= 0 || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func (s *service) fetchPlaylistPageDirect(ctx context.Context, c *Credentials, rawID string, pn, rn, source int) (playlistRowsPage, error) {
	data, err := s.winAPI(ctx, http.MethodGet, "service/playlist/"+rawID+"/musicList", [][2]string{
		{"pn", strconv.Itoa(pn)},
		{"rn", strconv.Itoa(rn)},
		{"source", strconv.Itoa(source)},
	}, nil, c, "", nil)
	if err != nil {
		return playlistRowsPage{}, err
	}
	rows := jArray(data, "list", "musicList")
	total := normalizePlaylistTotal(jInt64(data, "total"))
	page := playlistRowsPage{Rows: rows, RawIDs: playlistRowIDs(rows), Total: total}
	for _, row := range rows {
		if page.Total == nil {
			if t := normalizePlaylistTotal(jInt64(row, "total")); t != nil {
				page.Total = t
				break
			}
		}
	}
	return page, nil
}

func (s *service) fetchPlaylistPageWithRetry(ctx context.Context, c *Credentials, rawID string, pn, rn, source int) (playlistRowsPage, error) {
	page, err := s.fetchPlaylistPageDirect(ctx, c, rawID, pn, rn, source)
	if err == nil || bdIsSignedOut(err) {
		return page, err
	}
	select {
	case <-ctx.Done():
		return playlistRowsPage{}, ctx.Err()
	case <-time.After(180 * time.Millisecond):
	}
	page2, err2 := s.fetchPlaylistPageDirect(ctx, c, rawID, pn, rn, source)
	if err2 == nil {
		return page2, nil
	}
	return playlistRowsPage{}, err
}

// fetchAllPlaylistSongs 拉取公开/账号歌单全量曲目，采用先探测 source、再按
// total 并行批量补齐、最后顺序兜底的分页策略。
func (s *service) fetchAllPlaylistSongs(ctx context.Context, c *Credentials, rawID string, sourceOrder []int, preferredSource, rn, maxPages int) ([]Song, int, *int64, error) {
	if rn <= 0 {
		rn = bdPlaylistPageSize
	}
	if maxPages <= 0 {
		maxPages = bdPlaylistMaxPages
	}
	candidates := uniqueSources(append([]int{preferredSource}, sourceOrder...)...)
	if len(candidates) == 0 {
		candidates = []int{BDPlaylistOthers, BDPlaylistOwn, BDPlaylistFavorite}
	}
	var firstPage playlistRowsPage
	effective := candidates[0]
	foundValid := false
	var lastErr error
	firstTried := false
	for _, st := range candidates {
		pg, err := s.fetchPlaylistPageWithRetry(ctx, c, rawID, 1, rn, st)
		if err != nil {
			lastErr = err
			continue
		}
		if !firstTried {
			firstPage = pg
			effective = st
			foundValid = true
			firstTried = true
		}
		if len(pg.Rows) > 0 || (pg.Total != nil && *pg.Total > 0) {
			firstPage = pg
			effective = st
			foundValid = true
			break
		}
	}
	if !foundValid {
		if lastErr != nil {
			return nil, 0, nil, lastErr
		}
		return []Song{}, candidates[0], nil, nil
	}

	songs := make([]Song, 0, len(firstPage.Rows))
	for _, row := range firstPage.Rows {
		if song := parseSongWire(row); song != nil {
			songs = append(songs, *song)
		}
	}
	prevIDs := firstPage.RawIDs
	total := firstPage.Total
	if len(firstPage.Rows) == 0 && total == nil {
		return songs, effective, total, nil
	}
	if !shouldContinueBodianPlaylistPagination(1, rn, len(firstPage.Rows), total, nil, prevIDs, maxPages) {
		return songs, effective, total, nil
	}

	nextPage := 2
	stopped := false
	if total != nil {
		expectedPages := int((*total + int64(rn) - 1) / int64(rn))
		if expectedPages < 1 {
			expectedPages = 1
		}
		if expectedPages > maxPages {
			expectedPages = maxPages
		}
		for nextPage <= expectedPages && !stopped {
			batchEnd := nextPage + bdPlaylistParallelFactor - 1
			if batchEnd > expectedPages {
				batchEnd = expectedPages
			}
			pages := make([]playlistRowsPage, batchEnd-nextPage+1)
			errs := make([]error, len(pages))
			var wg sync.WaitGroup
			for i := range pages {
				pn := nextPage + i
				wg.Add(1)
				go func(idx, pageNum int) {
					defer wg.Done()
					pages[idx], errs[idx] = s.fetchPlaylistPageWithRetry(ctx, c, rawID, pageNum, rn, effective)
				}(i, pn)
			}
			wg.Wait()
			for i := range pages {
				pn := nextPage + i
				if errs[i] != nil {
					if bdIsSignedOut(errs[i]) {
						return nil, 0, nil, errs[i]
					}
					stopped = true
					break
				}
				pg := pages[i]
				if len(pg.Rows) == 0 || (len(prevIDs) > 0 && playlistIDsEqual(prevIDs, pg.RawIDs)) {
					stopped = true
					break
				}
				for _, row := range pg.Rows {
					if song := parseSongWire(row); song != nil {
						songs = append(songs, *song)
					}
				}
				prevIDs = pg.RawIDs
				if pg.Total != nil && *pg.Total > 0 && (total == nil || *pg.Total > *total) {
					v := *pg.Total
					total = &v
				}
				if pn >= maxPages {
					stopped = true
					break
				}
			}
			nextPage = batchEnd + 1
		}
		// total 是估算值；若末页仍为满页，再顺序兜底一页，避免服务端统计滞后漏歌。
		for !stopped && nextPage <= maxPages && len(prevIDs) >= rn {
			pg, err := s.fetchPlaylistPageWithRetry(ctx, c, rawID, nextPage, rn, effective)
			if err != nil {
				break
			}
			if len(pg.Rows) == 0 || (len(prevIDs) > 0 && playlistIDsEqual(prevIDs, pg.RawIDs)) {
				break
			}
			for _, row := range pg.Rows {
				if song := parseSongWire(row); song != nil {
					songs = append(songs, *song)
				}
			}
			currIDs := pg.RawIDs
			if pg.Total != nil && *pg.Total > 0 && (total == nil || *pg.Total > *total) {
				v := *pg.Total
				total = &v
			}
			more := shouldContinueBodianPlaylistPagination(nextPage, rn, len(pg.Rows), total, prevIDs, currIDs, maxPages)
			prevIDs = currIDs
			nextPage++
			if !more {
				break
			}
		}
		return songs, effective, total, nil
	}

	for nextPage <= maxPages {
		pg, err := s.fetchPlaylistPageWithRetry(ctx, c, rawID, nextPage, rn, effective)
		if err != nil {
			return nil, 0, nil, err
		}
		if len(pg.Rows) == 0 || (len(prevIDs) > 0 && playlistIDsEqual(prevIDs, pg.RawIDs)) {
			break
		}
		for _, row := range pg.Rows {
			if song := parseSongWire(row); song != nil {
				songs = append(songs, *song)
			}
		}
		currIDs := pg.RawIDs
		if pg.Total != nil && *pg.Total > 0 && (total == nil || *pg.Total > *total) {
			v := *pg.Total
			total = &v
		}
		more := shouldContinueBodianPlaylistPagination(nextPage, rn, len(pg.Rows), total, prevIDs, currIDs, maxPages)
		prevIDs = currIDs
		nextPage++
		if !more {
			break
		}
	}
	return songs, effective, total, nil
}

// ---------------------------------------------------------------------------
// 搜索与目录
// ---------------------------------------------------------------------------

func makeSearchResult[T any](items []T, start, size int, total *int64) SearchResult[T] {
	if items == nil {
		items = []T{}
	}
	out := SearchResult[T]{Items: items, Total: total}
	more := false
	if total != nil {
		more = int64(start+len(items)) < *total && len(items) > 0
	} else {
		more = len(items) >= size && size > 0
	}
	if more {
		n := start + size
		out.NextOffset = &n
	}
	return out
}

func (s *service) searchSongsWin(ctx context.Context, c *Credentials, keyword string, pn, rn int) ([]Song, *int64, error) {
	data, err := s.winAPI(ctx, http.MethodGet, "search/music/list", [][2]string{
		{"keyword", keyword}, {"pn", strconv.Itoa(pn)}, {"rn", strconv.Itoa(rn)}, {"correct", "1"},
	}, nil, c, "", nil)
	if err != nil {
		return nil, nil, err
	}
	rows := jArray(data, "resultList", "musicList", "list")
	items := make([]Song, 0, len(rows))
	for _, row := range rows {
		if song := parseSongWire(row); song != nil {
			items = append(items, *song)
		}
	}
	return items, jInt64(data, "total"), nil
}

func (s *service) searchArtistsWin(ctx context.Context, c *Credentials, keyword string, pn, rn int) ([]ArtistRef, *int64, error) {
	data, err := s.winAPI(ctx, http.MethodGet, "search/artist/list", [][2]string{
		{"keyword", keyword}, {"pn", strconv.Itoa(pn)}, {"rn", strconv.Itoa(rn)},
	}, nil, c, "", nil)
	if err != nil {
		return nil, nil, err
	}
	rows := jArray(data, "resultList", "artistList", "list")
	items := make([]ArtistRef, 0, len(rows))
	for _, row := range rows {
		if a := parseArtistRef(row); a != nil {
			items = append(items, *a)
		}
	}
	return items, jInt64(data, "total"), nil
}

func (s *service) searchAlbumsWin(ctx context.Context, c *Credentials, keyword string, pn, rn int) ([]AlbumRef, *int64, error) {
	data, err := s.winAPI(ctx, http.MethodGet, "search/album/list", [][2]string{
		{"keyword", keyword}, {"pn", strconv.Itoa(pn)}, {"rn", strconv.Itoa(rn)},
	}, nil, c, "", nil)
	if err != nil {
		return nil, nil, err
	}
	rows := jArray(data, "resultList", "albumList", "list")
	items := make([]AlbumRef, 0, len(rows))
	for _, row := range rows {
		if a := parseAlbumRef(row); a != nil {
			items = append(items, *a)
		}
	}
	return items, jInt64(data, "total"), nil
}

func (s *service) searchPlaylistsWin(ctx context.Context, c *Credentials, keyword string, pn, rn int) ([]Playlist, *int64, error) {
	data, err := s.winAPI(ctx, http.MethodGet, "search/playlist/list", [][2]string{
		{"keyword", keyword}, {"pn", strconv.Itoa(pn)}, {"rn", strconv.Itoa(rn)},
	}, nil, c, "", nil)
	if err != nil {
		return nil, nil, err
	}
	rows := jArray(data, "resultList", "playLists", "list")
	items := make([]Playlist, 0, len(rows))
	for _, row := range rows {
		if p := parsePlaylistWire(row, nil, false, false, true); p != nil {
			items = append(items, *p)
		}
	}
	return items, jInt64(data, "total"), nil
}

func (s *service) getSongWin(ctx context.Context, c *Credentials, musicID string) (*Song, error) {
	data, err := s.winAPI(ctx, http.MethodGet, "service/music/info", [][2]string{{"musicId", musicID}}, nil, c, "", nil)
	if err != nil {
		return nil, err
	}
	song := parseSongWire(data)
	if song == nil {
		// 某些响应把歌曲对象包在单元素数组中。
		if rows := jArray(data, "musicList", "list"); len(rows) > 0 {
			song = parseSongWire(rows[0])
		}
	}
	if song == nil {
		return nil, errors.New("波点歌曲不存在或已下架")
	}
	return song, nil
}

func (s *service) getArtistWin(ctx context.Context, c *Credentials, artistID string) (*ArtistDetail, error) {
	data, err := s.winAPI(ctx, http.MethodGet, "service/artist/"+artistID, nil, nil, c, "", nil)
	if err != nil {
		return nil, err
	}
	wire := jObj(data, "artistInfo", "artist")
	if wire == nil {
		wire = data
	}
	artist := parseArtistRef(wire)
	if artist == nil {
		artist = &ArtistRef{ID: artistID, Name: "未知歌手"}
	}
	if artist.ID == "" {
		artist.ID = artistID
	}
	intro := jText(wire, "desc", "info", "intro", "description", "artistDesc")
	if intro == "" {
		intro = jText(data, "desc", "intro", "description")
	}
	return &ArtistDetail{Artist: *artist, Intro: intro}, nil
}

func (s *service) getArtistSongsWin(ctx context.Context, c *Credentials, artistID string, pn, rn int) ([]Song, *int64, error) {
	data, err := s.winAPI(ctx, http.MethodGet, "service/artist/music/"+artistID, [][2]string{
		{"pn", strconv.Itoa(pn)}, {"rn", strconv.Itoa(rn)},
	}, nil, c, "", nil)
	if err != nil {
		return nil, nil, err
	}
	rows := jArray(data, "resultList", "musicList", "list")
	items := make([]Song, 0, len(rows))
	for _, row := range rows {
		if song := parseSongWire(row); song != nil {
			items = append(items, *song)
		}
	}
	return items, jInt64(data, "total"), nil
}

func (s *service) getArtistAlbumsWin(ctx context.Context, c *Credentials, artistID string, pn, rn int) ([]AlbumRef, *int64, error) {
	data, err := s.winAPI(ctx, http.MethodGet, "service/artist/album/"+artistID, [][2]string{
		{"pn", strconv.Itoa(pn)}, {"rn", strconv.Itoa(rn)},
	}, nil, c, "", nil)
	if err != nil {
		return nil, nil, err
	}
	rows := jArray(data, "resultList", "albumList", "list")
	items := make([]AlbumRef, 0, len(rows))
	for _, row := range rows {
		if a := parseAlbumRef(row); a != nil {
			items = append(items, *a)
		}
	}
	return items, jInt64(data, "total"), nil
}

func (s *service) getAlbumWin(ctx context.Context, c *Credentials, albumID string) (*AlbumRef, string, error) {
	data, err := s.winAPI(ctx, http.MethodGet, "service/album/"+albumID, nil, nil, c, "", nil)
	if err != nil {
		return nil, "", err
	}
	wire := jObj(data, "albumInfo", "album")
	if wire == nil {
		wire = data
	}
	album := parseAlbumRef(wire)
	if album == nil {
		album = &AlbumRef{ID: albumID, Name: "未知专辑"}
	}
	if album.ID == "" {
		album.ID = albumID
	}
	intro := jText(wire, "info", "intro", "description", "desc", "albumInfo")
	if intro == "" {
		intro = jText(data, "info", "intro", "description", "desc")
	}
	if intro != "" {
		album.Intro = intro
	}
	return album, intro, nil
}

func (s *service) getAlbumSongsWin(ctx context.Context, c *Credentials, albumID string, pn, rn int) ([]Song, *int64, error) {
	data, err := s.winAPI(ctx, http.MethodGet, "service/album/music/"+albumID, [][2]string{
		{"pn", strconv.Itoa(pn)}, {"rn", strconv.Itoa(rn)},
	}, nil, c, "", nil)
	if err != nil {
		return nil, nil, err
	}
	rows := jArray(data, "resultList", "musicList", "list")
	items := make([]Song, 0, len(rows))
	for _, row := range rows {
		if song := parseSongWire(row); song != nil {
			items = append(items, *song)
		}
	}
	return items, jInt64(data, "total"), nil
}

// ---------------------------------------------------------------------------
// 歌单信息与公开歌单
// ---------------------------------------------------------------------------

func (s *service) playlistInfoWin(ctx context.Context, c *Credentials, rawID, source string) (obj, error) {
	params := [][2]string{}
	if strings.TrimSpace(source) != "" && source != "0" {
		params = append(params, [2]string{"source", source})
	}
	return s.winAPI(ctx, http.MethodGet, "service/playlist/info/"+rawID, params, nil, c, "", nil)
}

type playlistInfoCandidate struct {
	Data   obj
	Source int
	Count  int
}

func pickPlaylistInfo(infos []playlistInfoCandidate) *playlistInfoCandidate {
	var best *playlistInfoCandidate
	for i := range infos {
		c := &infos[i]
		if c.Data == nil || jText(c.Data, "name", "title", "playlistName") == "" {
			continue
		}
		if best == nil {
			best = c
			continue
		}
		if c.Count > best.Count {
			best = c
		}
	}
	return best
}

// loadPublicPlaylist 读取任意可公开访问的歌单及其全部曲目。
func (s *service) loadPublicPlaylist(ctx context.Context, c *Credentials, inputID string, sourceOverride int) (*PlaylistDetail, error) {
	parsedSource, rawID, ok := parsePlaylistID(inputID)
	if !ok {
		return nil, errors.New("波点歌单编号格式不正确")
	}
	preferred := sourceOverride
	if preferred <= 0 {
		preferred = parsedSource
	}
	sourceOrder := uniqueSources(preferred, BDPlaylistOthers, BDPlaylistOwn, BDPlaylistFavorite)
	infos := make([]playlistInfoCandidate, 0, len(sourceOrder))
	for _, st := range sourceOrder {
		data, err := s.playlistInfoWin(ctx, c, rawID, strconv.Itoa(st))
		if err != nil {
			continue
		}
		name := jText(data, "name", "title", "playlistName")
		if name == "" {
			continue
		}
		count := jInt(data, "musicCount", "musicCnt", "musicnum", "musicNum", "songCount", "songNum", "total", "count", "music_count", "song_count", "trackCount")
		infos = append(infos, playlistInfoCandidate{Data: data, Source: st, Count: count})
	}
	chosen := pickPlaylistInfo(infos)
	if chosen == nil {
		return nil, errors.New("波点歌单不存在或暂不可查看")
	}
	songs, effectiveSource, _, err := s.fetchAllPlaylistSongs(ctx, c, rawID, sourceOrder, chosen.Source, bdPlaylistPageSize, bdPlaylistMaxPages)
	if err != nil {
		return nil, err
	}
	forced := effectiveSource
	if preferred > 0 {
		forced = preferred
	} else if parsedSource > 0 {
		forced = parsedSource
	}
	playlist := parsePlaylistWire(chosen.Data, &forced, false, false, true)
	if playlist == nil {
		return nil, errors.New("波点歌单信息解析失败")
	}
	playlist.ID = playlistID(forced, rawID)
	playlist.RawID = rawID
	playlist.SourceType = forced
	playlist.TrackCount = len(songs)
	playlist.Writable = false
	playlist.Owned = false
	playlist.Favorite = false
	return &PlaylistDetail{Playlist: *playlist, Songs: songs, Total: len(songs), EffectiveSource: effectiveSource}, nil
}
