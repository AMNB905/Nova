package bd

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
)

func bdUserParams(uid string) [][2]string {
	return [][2]string{{"userId", uid}, {"fromUid", uid}}
}

func appendParams(base [][2]string, extra ...[2]string) [][2]string {
	out := make([][2]string, 0, len(base)+len(extra))
	out = append(out, base...)
	out = append(out, extra...)
	return out
}

func bdPlaylistRowCount(data obj) int {
	return jInt(data, "musicCount", "musicCnt", "musicnum", "musicNum", "songCount", "songNum", "total", "count", "music_count", "song_count", "trackCount")
}

func (s *service) fondPlaylistWin(ctx context.Context, c *Credentials) (obj, error) {
	return s.winAPI(ctx, http.MethodGet, "service/playlist/fond", bdUserParams(c.UID), nil, c, "", nil)
}

// loadPlaylists 汇总红心歌单、自建歌单与收藏歌单。
func (s *service) loadPlaylists(ctx context.Context, c *Credentials) ([]Playlist, error) {
	result := make([]Playlist, 0, 12)
	seenRaw := map[string]bool{}
	seenCollected := map[string]bool{}
	fondRawID := ""

	fondData, ferr := s.fondPlaylistWin(ctx, c)
	if ferr == nil && fondData != nil {
		fondRawID = rawIDText(fondData, "id", "playlistId", "playListId")
		if fondRawID != "" {
			forced := BDPlaylistOwn
			if p := parsePlaylistWire(fondData, &forced, true, true, false); p != nil {
				p.ID = playlistID(BDPlaylistOwn, fondRawID)
				p.RawID = fondRawID
				p.SourceType = BDPlaylistOwn
				p.Owned = true
				p.Writable = true
				p.Favorite = true
				result = append(result, *p)
				seenRaw[fondRawID] = true
			}
		}
	}

	// 自建歌单
	const ownMaxPages = 10
	var ownPrevIDs []string
	for pn := 1; pn <= ownMaxPages; pn++ {
		data, err := s.winAPI(ctx, http.MethodGet, "service/playlist/userCreate",
			appendParams(bdUserParams(c.UID), [2]string{"pn", strconv.Itoa(pn)}, [2]string{"rn", "100"}), nil, c, "", nil)
		if err != nil {
			if pn == 1 {
				// 自建歌单为空或接口异常不阻断其它歌单返回。
				break
			}
			break
		}
		rows := jArray(data, "playLists", "list", "resultList")
		if len(rows) == 0 {
			break
		}
		currIDs := playlistRowIDs(rows)
		if len(ownPrevIDs) > 0 && playlistIDsEqual(ownPrevIDs, currIDs) {
			break
		}
		for _, row := range rows {
			rawID := rawIDText(row, "id", "playlistId", "playListId")
			if rawID == "" {
				continue
			}
			if rawID == fondRawID {
				forced := BDPlaylistOwn
				if p := parsePlaylistWire(row, &forced, true, true, false); p != nil {
					for i := range result {
						if result[i].ID == playlistID(BDPlaylistOwn, rawID) {
							if strings.TrimSpace(p.Name) != "" && p.Name != "我喜欢的音乐" {
								result[i].Name = p.Name
							}
							if p.ArtworkURL != "" {
								result[i].ArtworkURL = p.ArtworkURL
							}
							if p.TrackCount > 0 {
								result[i].TrackCount = p.TrackCount
							}
						}
					}
				}
				continue
			}
			if seenRaw[rawID] {
				continue
			}
			seenRaw[rawID] = true
			forced := BDPlaylistOwn
			if p := parsePlaylistWire(row, &forced, true, false, false); p != nil {
				p.ID = playlistID(BDPlaylistOwn, rawID)
				p.RawID = rawID
				p.SourceType = BDPlaylistOwn
				p.Owned = true
				p.Writable = true
				p.Favorite = false
				result = append(result, *p)
			}
		}
		more := shouldContinueBodianPlaylistPagination(pn, 100, len(rows), normalizePlaylistTotal(jInt64(data, "total")), ownPrevIDs, currIDs, ownMaxPages)
		ownPrevIDs = currIDs
		if !more {
			break
		}
	}

	// 收藏歌单（sourceType=4；6/7 为专辑/歌手，跳过）
	const collectMaxPages = 20
	var colPrevIDs []string
	for pn := 1; pn <= collectMaxPages; pn++ {
		data, err := s.winAPI(ctx, http.MethodGet, "service/collect/4/list",
			appendParams(bdUserParams(c.UID), [2]string{"pn", strconv.Itoa(pn)}, [2]string{"rn", "100"}), nil, c, "", nil)
		if err != nil {
			break
		}
		rows := jArray(data, "playLists", "list", "resultList")
		if len(rows) == 0 {
			break
		}
		currIDs := playlistRowIDs(rows)
		if len(colPrevIDs) > 0 && playlistIDsEqual(colPrevIDs, currIDs) {
			break
		}
		for _, row := range rows {
			st := jInt(row, "sourceType", "source_type", "source")
			if st == BDPlaylistAlbum || st == BDPlaylistArtist {
				continue
			}
			rawID := rawIDText(row, "id", "playlistId", "playListId")
			if rawID == "" {
				continue
			}
			if st <= 0 {
				st = BDPlaylistOthers
			}
			key := "c:" + rawID
			if seenCollected[key] {
				continue
			}
			seenCollected[key] = true
			forced := st
			if p := parsePlaylistWire(row, &forced, false, false, false); p != nil {
				p.ID = playlistID(st, rawID)
				p.RawID = rawID
				p.SourceType = st
				p.Owned = false
				p.Writable = false
				p.Favorite = false
				result = append(result, *p)
			}
		}
		more := shouldContinueBodianPlaylistPagination(pn, 100, len(rows), normalizePlaylistTotal(jInt64(data, "total")), colPrevIDs, currIDs, collectMaxPages)
		colPrevIDs = currIDs
		if !more {
			break
		}
	}
	return result, nil
}

// loadAccountPlaylistSongs 读取当前账号可见歌单的完整曲目（含红心/自建/收藏）。
func (s *service) loadAccountPlaylistSongs(ctx context.Context, c *Credentials, inputID string, sourceOverride int) (*PlaylistDetail, error) {
	parsedSource, rawID, ok := parsePlaylistID(inputID)
	if !ok {
		return nil, errors.New("波点歌单编号格式不正确")
	}
	preferred := sourceOverride
	if preferred <= 0 {
		preferred = parsedSource
	}
	sourceOrder := uniqueSources(preferred, BDPlaylistOwn, BDPlaylistOthers, BDPlaylistFavorite)
	infos := make([]playlistInfoCandidate, 0, len(sourceOrder))
	for _, st := range sourceOrder {
		data, err := s.playlistInfoWin(ctx, c, rawID, strconv.Itoa(st))
		if err != nil || data == nil {
			continue
		}
		if jText(data, "name", "title", "playlistName") == "" {
			continue
		}
		infos = append(infos, playlistInfoCandidate{
			Data:   data,
			Source: st,
			Count:  bdPlaylistRowCount(data),
		})
	}
	chosen := pickPlaylistInfo(infos)
	if chosen == nil {
		return nil, errors.New("波点歌单不存在或暂不可查看")
	}
	fetchOrder := uniqueSources(chosen.Source, preferred, BDPlaylistOwn, BDPlaylistOthers, BDPlaylistFavorite)
	songs, effectiveSource, _, err := s.fetchAllPlaylistSongs(ctx, c, rawID, fetchOrder, chosen.Source, bdPlaylistPageSize, bdPlaylistMaxPages)
	if err != nil {
		return nil, err
	}
	favorite := false
	if fondData, ferr := s.fondPlaylistWin(ctx, c); ferr == nil && fondData != nil {
		if fondRaw := rawIDText(fondData, "id", "playlistId", "playListId"); fondRaw != "" && fondRaw == rawID {
			favorite = true
		}
	}
	creatorID := rawIDText(chosen.Data, "creatorId", "creator_id", "uid")
	owned := chosen.Source == BDPlaylistOwn || favorite || (creatorID != "" && creatorID == c.UID)
	forced := chosen.Source
	if owned {
		forced = BDPlaylistOwn
	}
	playlist := parsePlaylistWire(chosen.Data, &forced, owned, favorite, false)
	if playlist == nil {
		playlist = &Playlist{}
	}
	playlist.ID = playlistID(forced, rawID)
	playlist.RawID = rawID
	playlist.SourceType = forced
	playlist.TrackCount = len(songs)
	playlist.Owned = owned
	playlist.Writable = owned
	playlist.Favorite = favorite
	return &PlaylistDetail{
		Playlist:        *playlist,
		Songs:           songs,
		Total:           len(songs),
		EffectiveSource: effectiveSource,
	}, nil
}

func (s *service) createPlaylist(ctx context.Context, c *Credentials, name string) (*Playlist, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("歌单名称不能为空")
	}
	data, err := s.winAPI(ctx, http.MethodPost, "service/playlist", nil, map[string]any{
		"name": name, "private": false,
	}, c, "", nil)
	if err != nil {
		return nil, err
	}
	rawID := rawIDText(data, "id", "playlistId", "playListId")
	if rawID == "" {
		return nil, errors.New("波点歌单创建失败：未返回歌单编号")
	}
	return &Playlist{
		ID:         playlistID(BDPlaylistOwn, rawID),
		RawID:      rawID,
		SourceType: BDPlaylistOwn,
		Name:       name,
		TrackCount: 0,
		Owned:      true,
		Writable:   true,
		Favorite:   false,
		PlatformData: map[string]string{
			BodianPlaylistRaw: rawID,
			BodianPlaylistSrc: strconv.Itoa(BDPlaylistOwn),
		},
	}, nil
}

func (s *service) editPlaylist(ctx context.Context, c *Credentials, inputID, name string, description *string) (*Playlist, error) {
	_, rawID, ok := parsePlaylistID(inputID)
	if !ok {
		return nil, errors.New("波点歌单编号格式不正确")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("歌单名称不能为空")
	}
	rawInt, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || rawInt <= 0 {
		return nil, errors.New("波点歌单编号格式不正确")
	}
	current, curErr := s.playlistInfoWin(ctx, c, rawID, strconv.Itoa(BDPlaylistOwn))
	if curErr != nil || current == nil {
		current = obj{}
	}
	desc := jText(current, "description", "desc", "info")
	if description != nil {
		desc = strings.TrimSpace(*description)
	}
	pic := jText(current, "pic", "cover", "img")
	_, err = s.winAPI(ctx, http.MethodPut, "service/playlist", nil, map[string]any{
		"id":           rawInt,
		"name":         name,
		"description":  desc,
		"pic":          pic,
		"categoryList": []any{},
	}, c, "", nil)
	if err != nil {
		return nil, err
	}
	forced := BDPlaylistOwn
	playlist := parsePlaylistWire(current, &forced, true, false, false)
	if playlist == nil {
		playlist = &Playlist{}
	}
	playlist.ID = playlistID(BDPlaylistOwn, rawID)
	playlist.RawID = rawID
	playlist.SourceType = BDPlaylistOwn
	playlist.Name = name
	playlist.Description = desc
	playlist.Owned = true
	playlist.Writable = true
	if playlist.PlatformData == nil {
		playlist.PlatformData = map[string]string{}
	}
	playlist.PlatformData[BodianPlaylistRaw] = rawID
	playlist.PlatformData[BodianPlaylistSrc] = strconv.Itoa(BDPlaylistOwn)
	if pic != "" {
		playlist.PlatformData[BodianPlaylistPic] = pic
	}
	if desc != "" {
		playlist.PlatformData[BodianPlaylistDesc] = desc
	}
	return playlist, nil
}

func (s *service) deletePlaylist(ctx context.Context, c *Credentials, inputID string) error {
	_, rawID, ok := parsePlaylistID(inputID)
	if !ok {
		return errors.New("波点歌单编号格式不正确")
	}
	rawInt, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || rawInt <= 0 {
		return errors.New("波点歌单编号格式不正确")
	}
	_, err = s.winAPI(ctx, http.MethodDelete, "service/playlist", nil, map[string]any{
		"playlistIds": []int64{rawInt},
	}, c, "", nil)
	return err
}

func (s *service) mutatePlaylistSongs(ctx context.Context, c *Credentials, inputID string, trackIDs []int64, add bool) error {
	_, rawID, ok := parsePlaylistID(inputID)
	if !ok {
		return errors.New("波点歌单编号格式不正确")
	}
	rawInt, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || rawInt <= 0 {
		return errors.New("波点歌单编号格式不正确")
	}
	if len(trackIDs) == 0 {
		return errors.New("缺少歌曲 musicId")
	}
	apiPath := "service/playlist/music"
	if !add {
		apiPath = "service/playlist/music/delete"
	}
	_, err = s.winAPI(ctx, http.MethodPost, apiPath, nil, map[string]any{
		"playListId":  rawInt,
		"musicIdList": trackIDs,
	}, c, "", nil)
	return err
}

func (s *service) likeSong(ctx context.Context, c *Credentials, musicID string, liked bool) (string, error) {
	fond, err := s.fondPlaylistWin(ctx, c)
	if err != nil {
		return "", err
	}
	fondRaw := rawIDText(fond, "id", "playlistId", "playListId")
	if fondRaw == "" {
		return "", errors.New("当前波点账号尚未初始化红心歌单")
	}
	trackInt, err := strconv.ParseInt(strings.TrimSpace(musicID), 10, 64)
	if err != nil || trackInt <= 0 {
		return "", errors.New("波点歌曲编号格式不正确")
	}
	if err := s.mutatePlaylistSongs(ctx, c, playlistID(BDPlaylistOwn, fondRaw), []int64{trackInt}, liked); err != nil {
		return "", err
	}
	return fondRaw, nil
}

// likeState 扫描红心歌单判断歌曲是否已喜欢。
func (s *service) likeState(ctx context.Context, c *Credentials, musicID string) (bool, error) {
	fond, err := s.fondPlaylistWin(ctx, c)
	if err != nil {
		return false, err
	}
	fondRaw := rawIDText(fond, "id", "playlistId", "playListId")
	if fondRaw == "" {
		return false, nil
	}
	rn := bdPlaylistPageSize
	var prevIDs []string
	total := normalizePlaylistTotal(jInt64(fond, "total"))
	for pn := 1; pn <= bdPlaylistMaxPages; pn++ {
		pg, err := s.fetchPlaylistPageWithRetry(ctx, c, fondRaw, pn, rn, BDPlaylistOwn)
		if err != nil {
			return false, err
		}
		for _, id := range pg.RawIDs {
			if id == musicID {
				return true, nil
			}
		}
		if pg.Total != nil && *pg.Total > 0 && (total == nil || *pg.Total > *total) {
			v := *pg.Total
			total = &v
		}
		if !shouldContinueBodianPlaylistPagination(pn, rn, len(pg.Rows), total, prevIDs, pg.RawIDs, bdPlaylistMaxPages) {
			break
		}
		prevIDs = pg.RawIDs
	}
	return false, nil
}

func (s *service) collectState(ctx context.Context, c *Credentials, source int, rawID string) (bool, error) {
	data, err := s.winAPI(ctx, http.MethodGet, "service/collect/multipleState", [][2]string{
		{"source", strconv.Itoa(source)},
		{"sourceIds", rawID},
	}, nil, c, "", nil)
	if err != nil {
		return false, err
	}
	if data == nil {
		return false, nil
	}
	if v := jBoolPtr(data, "collect", "isCollect", "collected", "is_collected", "state"); v != nil {
		return *v, nil
	}
	rows := jArray(data, "resultList", "list", "result", "states")
	for _, row := range rows {
		rid := rawIDText(row, "id", "sourceId", "source_id", "sourceID")
		if rid == "" || rid == rawID {
			if v := jBoolPtr(row, "collect", "isCollect", "collected", "is_collected", "state"); v != nil {
				return *v, nil
			}
			if v, ok := row[rawID]; ok {
				if b := optBool(v); b != nil {
					return *b, nil
				}
				if sub := jObj(map[string]any{"v": v}, "v"); sub != nil {
					if b := jBoolPtr(sub, "collect", "isCollect", "collected", "state"); b != nil {
						return *b, nil
					}
				}
			}
		}
	}
	if v, ok := data[rawID]; ok {
		if b := optBool(v); b != nil {
			return *b, nil
		}
		if sub, ok := v.(map[string]any); ok {
			if b := jBoolPtr(sub, "collect", "isCollect", "collected", "state"); b != nil {
				return *b, nil
			}
		}
	}
	return false, nil
}

func (s *service) collectWrite(ctx context.Context, c *Credentials, source int, rawID string, collect bool) error {
	rawInt, err := strconv.ParseInt(strings.TrimSpace(rawID), 10, 64)
	if err != nil || rawInt <= 0 {
		return errors.New("目标编号格式不正确")
	}
	uidInt, err := strconv.ParseInt(strings.TrimSpace(c.UID), 10, 64)
	if err != nil || uidInt <= 0 {
		return errors.New("波点账号 UID 无效")
	}
	op := 2
	if collect {
		op = 1
	}
	_, err = s.winAPI(ctx, http.MethodPost, "service/collect", nil, map[string]any{
		"source":   source,
		"sourceId": []int64{rawInt},
		"op":       op,
		"uid":      uidInt,
		"token":    c.Token,
	}, c, "", nil)
	return err
}

func (s *service) loadCollectedAlbums(ctx context.Context, c *Credentials) ([]AlbumRef, error) {
	const maxPages = 20
	albums := make([]AlbumRef, 0, 12)
	seen := map[string]bool{}
	for pn := 1; pn <= maxPages; pn++ {
		data, err := s.winAPI(ctx, http.MethodGet, "service/collect/4/list",
			appendParams(bdUserParams(c.UID), [2]string{"pn", strconv.Itoa(pn)}, [2]string{"rn", "100"}), nil, c, "", nil)
		if err != nil {
			if pn == 1 {
				return nil, err
			}
			break
		}
		rows := jArray(data, "playLists", "list", "albumList", "albums", "resultList")
		if len(rows) == 0 {
			break
		}
		for _, row := range rows {
			st := jInt(row, "sourceType", "source_type", "source")
			if st != BDPlaylistAlbum {
				continue
			}
			album := parseAlbumRef(row)
			if album == nil || album.ID == "" {
				continue
			}
			if seen[album.ID] {
				continue
			}
			seen[album.ID] = true
			albums = append(albums, *album)
		}
		total := normalizePlaylistTotal(jInt64(data, "total"))
		more := len(rows) >= 100
		if total != nil {
			more = pn*100 < int(*total)
		}
		if !more {
			break
		}
	}
	return albums, nil
}

func (s *service) loadFollowedArtists(ctx context.Context, c *Credentials) ([]ArtistRef, error) {
	const maxPages = 20
	artists := make([]ArtistRef, 0, 12)
	seen := map[string]bool{}
	appendRows := func(rows []obj) {
		for _, row := range rows {
			a := parseArtistRef(row)
			if a == nil || a.ID == "" {
				continue
			}
			if seen[a.ID] {
				continue
			}
			seen[a.ID] = true
			artists = append(artists, *a)
		}
	}
	var firstErr error
	for pn := 1; pn <= maxPages; pn++ {
		data, err := s.winAPI(ctx, http.MethodGet, "service/collect/7/list",
			appendParams(bdUserParams(c.UID), [2]string{"pn", strconv.Itoa(pn)}, [2]string{"rn", "100"}), nil, c, "", nil)
		if err != nil {
			if pn == 1 {
				firstErr = err
			}
			break
		}
		rows := jArray(data, "artists", "artistList", "resultList", "list")
		if len(rows) == 0 {
			break
		}
		appendRows(rows)
		total := normalizePlaylistTotal(jInt64(data, "total"))
		more := len(rows) >= 100
		if total != nil {
			more = pn*100 < int(*total)
		}
		if !more {
			break
		}
	}
	if len(artists) == 0 {
		// 旧账号可能只能从混合收藏列表里筛选 sourceType=7。
		data, err := s.winAPI(ctx, http.MethodGet, "service/collect/4/list",
			appendParams(bdUserParams(c.UID), [2]string{"pn", "1"}, [2]string{"rn", "100"}), nil, c, "", nil)
		if err == nil {
			rows := jArray(data, "playLists", "list", "resultList")
			filtered := make([]obj, 0)
			for _, row := range rows {
				if jInt(row, "sourceType", "source_type", "source") == BDPlaylistArtist {
					filtered = append(filtered, row)
				}
			}
			appendRows(filtered)
		}
		if len(artists) == 0 && firstErr != nil {
			return nil, firstErr
		}
	}
	return artists, nil
}

func parseDailySongsPayload(data obj) []Song {
	if data == nil {
		return nil
	}
	parseRows := func(rows []obj) []Song {
		out := make([]Song, 0, len(rows))
		for _, row := range rows {
			if song := parseSongWire(row); song != nil {
				out = append(out, *song)
			}
		}
		return out
	}
	if songs := parseRows(jArray(data, "musicList", "list", "songs")); len(songs) > 0 {
		return songs
	}
	blocks := jArray(data, "songList")
	if len(blocks) == 0 {
		return nil
	}
	chosen := -1
	for i, b := range blocks {
		if jIntVal(b, "id") == 0 {
			chosen = i
			break
		}
	}
	if chosen < 0 {
		for i, b := range blocks {
			if strings.Contains(jText(b, "title", "name"), "日推") {
				chosen = i
				break
			}
		}
	}
	if chosen < 0 {
		chosen = 0
	}
	block := blocks[chosen]
	return parseRows(jArray(block, "songs", "musicList", "list"))
}

func (s *service) loadDailySongs(ctx context.Context, c *Credentials) (*DailyResult, error) {
	if data, err := s.winAPI(ctx, http.MethodGet, "service/home/aiPlaylistDetail", [][2]string{
		{"index", "0"}, {"fromUid", c.UID},
	}, nil, c, "", nil); err == nil {
		if songs := parseDailySongsPayload(data); len(songs) > 0 {
			return &DailyResult{Songs: songs, Title: "每日推荐", Source: "aiPlaylistDetail"}, nil
		}
	}
	for _, moduleID := range []string{"1", "3"} {
		if data, err := s.winAPI(ctx, http.MethodGet, "service/home/module", [][2]string{
			{"moduleId", moduleID}, {"fromUid", c.UID},
		}, nil, c, "", nil); err == nil {
			if songs := parseDailySongsPayload(data); len(songs) > 0 {
				return &DailyResult{Songs: songs, Title: "每日推荐", Source: "module" + moduleID}, nil
			}
		}
	}
	return nil, errors.New("波点每日推荐暂不可用")
}
