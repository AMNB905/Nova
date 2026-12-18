package kg

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
)

const kugouCatalogGateway = "https://gateway.kugou.com"

var (
	kgHashPattern       = regexp.MustCompile(`(?i)^[a-f0-9]{32}$`)
	kgArtistArrayKeys   = []string{"Singers", "singers", "singerinfo", "singer_info", "author", "authors"}
	kgArtistDisplaySeps = []string{"、", "/", " / ", " & ", "&", ", ", ",", "，", "; "}
	kugouPlaylistPubKey = "kugou_public_playlist"
)

// kgCatalogText mirrors JsonObject.kgText: trimmed, non-blank and not literal "null".
func kgCatalogText(m map[string]any, keys ...string) string {
	if m == nil {
		return ""
	}
	for _, k := range keys {
		if s, ok := scalarText(m[k]); ok {
			s = strings.TrimSpace(s)
			if s != "" && s != "null" {
				return s
			}
		}
	}
	return ""
}

func kgCatalogInt(m map[string]any, keys ...string) (int, bool) {
	t := kgCatalogText(m, keys...)
	if t == "" {
		return 0, false
	}
	n, ok := parseIntLoose(t)
	return n, ok
}

func kgCatalogLong(m map[string]any, keys ...string) (int64, bool) {
	t := kgCatalogText(m, keys...)
	if t == "" {
		return 0, false
	}
	return parseLongLoose(t)
}

func parseIntLoose(s string) (int, bool) {
	if n, ok := parseLongLoose(s); ok {
		return int(n), true
	}
	return 0, false
}

func parseLongLoose(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	var n int64
	neg := false
	i := 0
	if s[0] == '-' {
		neg = true
		i = 1
	}
	if i >= len(s) {
		return 0, false
	}
	for ; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int64(c-'0')
	}
	if neg {
		n = -n
	}
	return n, true
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func checkKugouCatalogResponse(root map[string]any) error {
	status, ok := kgCatalogInt(root, "status")
	if !ok || status != 1 {
		return errors.New("酷狗资料暂时不可用，请稍后重试")
	}
	if code, ok := kgCatalogInt(root, "errcode", "error_code"); ok && code != 0 {
		return errors.New("酷狗资料暂时不可用，请稍后重试")
	}
	return nil
}

// kugouCatalogGet mirrors KugouCatalogProvider.get with its LRU response cache.
func (s *service) kugouCatalogGet(ctx context.Context, path string, params map[string]string) (map[string]any, error) {
	rawURL := buildURL(kugouCatalogGateway+"/api/v3/"+path, params)
	if cached, ok := s.catalog.get(rawURL); ok {
		return cached, nil
	}
	headers := map[string]string{
		"Referer":    "https://www.kugou.com/",
		"User-Agent": kugouWebUA,
		"x-router":   "mobilecdn.kugou.com",
	}
	root, err := s.kugouPublicRaw(ctx, rawURL, headers)
	if err != nil || root == nil {
		return nil, errors.New("酷狗资料暂时不可用，请稍后重试")
	}
	if err := checkKugouCatalogResponse(root); err != nil {
		return nil, err
	}
	s.catalog.put(rawURL, root)
	return root, nil
}

// kugouCatalogSlice mirrors kugouCatalogSlice(items, offset, limit).
func kugouCatalogSlice[T any](items []T, offset, limit int) SearchResult[T] {
	start := offset
	if start < 0 {
		start = 0
	}
	size := clampInt(limit, 1, 100)
	if start > len(items) {
		start = len(items)
	}
	end := start + size
	if end > len(items) {
		end = len(items)
	}
	selected := items[start:end]
	var nextPtr *int
	if end < len(items) {
		v := end
		nextPtr = &v
	}
	total := int64(len(items))
	return SearchResult[T]{Items: selected, NextOffset: nextPtr, Total: &total}
}

func dedupeArtists(artists []ArtistRef) []ArtistRef {
	seen := map[string]bool{}
	out := make([]ArtistRef, 0, len(artists))
	for _, a := range artists {
		key := a.ID
		if key == "" {
			key = "name:" + a.Name
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, a)
	}
	return out
}

func dedupeAlbums(albums []AlbumRef) []AlbumRef {
	seen := map[string]bool{}
	out := make([]AlbumRef, 0, len(albums))
	for _, a := range albums {
		key := a.ID
		if key == "" {
			key = "name:" + a.Name
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, a)
	}
	return out
}

func dedupeSongs(songs []Song) []Song {
	seen := map[string]bool{}
	out := make([]Song, 0, len(songs))
	for _, s := range songs {
		key := songStableKey(&s)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, s)
	}
	return out
}

func songStableKey(s *Song) string {
	if s == nil {
		return ""
	}
	if s.RemoteID != "" {
		return "kugou:" + strings.ToLower(s.RemoteID)
	}
	return "kugou:" + s.ID
}

// parseKugouCatalogArtist mirrors parseKugouCatalogArtist.
func parseKugouCatalogArtist(item map[string]any) *ArtistRef {
	if item == nil {
		return nil
	}
	id := kgNumericID(kgCatalogText(item, "singerid", "singer_id", "id", "author_id"))
	if id == "" {
		return nil
	}
	name := kgClean(kgCatalogText(item, "singername", "singer_name", "name", "author_name"))
	if name == "" {
		return nil
	}
	artist := &ArtistRef{
		ID:         id,
		Name:       name,
		ArtworkURL: kgArtwork(kgCatalogText(item, "imgurl", "avatar", "image", "Image")),
	}
	if n, ok := kgCatalogInt(item, "songcount", "song_count"); ok && n >= 0 {
		v := n
		artist.SongCount = &v
	}
	if n, ok := kgCatalogInt(item, "albumcount", "album_count"); ok && n >= 0 {
		v := n
		artist.AlbumCount = &v
	}
	if alias := kgClean(kgCatalogText(item, "alias")); alias != "" {
		artist.Aliases = []string{alias}
	}
	return artist
}

func kgArtistRows(item map[string]any) []any {
	var rows []any
	for _, key := range kgArtistArrayKeys {
		rows = append(rows, arrAt(item, key)...)
	}
	return rows
}

// parseKugouCatalogArtists mirrors parseKugouCatalogArtists.
func parseKugouCatalogArtists(item map[string]any) []ArtistRef {
	if item == nil {
		return nil
	}
	var artists []ArtistRef
	for _, row := range kgArtistRows(item) {
		if obj, ok := row.(map[string]any); ok {
			if a := parseKugouCatalogArtist(obj); a != nil {
				artists = append(artists, *a)
			}
		}
	}
	artists = dedupeArtists(artists)
	if len(artists) > 0 {
		return artists
	}
	name := kgClean(kgCatalogText(item, "SingerName", "singername", "singer_name", "author_name"))
	if name == "" || strings.Contains(name, "、") {
		return nil
	}
	scalarID := kgNumericID(kgCatalogText(item, "singerid", "singer_id", "author_id"))
	if scalarID == "" {
		var ids []string
		for _, raw := range arrAt(item, "SingerId") {
			if s, ok := scalarText(raw); ok {
				if id := kgNumericID(s); id != "" {
					ids = append(ids, id)
				}
			}
		}
		if len(ids) == 1 {
			scalarID = ids[0]
		}
	}
	if scalarID == "" {
		return nil
	}
	return []ArtistRef{{
		ID:         scalarID,
		Name:       name,
		ArtworkURL: kgArtwork(kgCatalogText(item, "singer_img", "singerimg")),
	}}
}

func kgArtistNamesCoverDisplay(artists []ArtistRef, display string) bool {
	names := make([]string, 0, len(artists))
	for _, a := range artists {
		names = append(names, a.Name)
	}
	for _, sep := range kgArtistDisplaySeps {
		if strings.Join(names, sep) == display {
			return true
		}
	}
	return false
}

// kugouCatalogArtistReferencesComplete mirrors kugouCatalogArtistReferencesComplete.
func kugouCatalogArtistReferencesComplete(item map[string]any) bool {
	rows := kgArtistRows(item)
	if len(rows) == 0 {
		return false
	}
	var artists []ArtistRef
	for _, row := range rows {
		if obj, ok := row.(map[string]any); ok {
			if a := parseKugouCatalogArtist(obj); a != nil {
				artists = append(artists, *a)
			}
		}
	}
	if len(artists) != len(rows) {
		return false
	}
	display := kgClean(kgCatalogText(item, "SingerName", "singername", "choricsinger", "singer_name"))
	if display == "" {
		filename := kgClean(kgCatalogText(item, "filename", "FileName", "name", "file_name"))
		if parts := strings.SplitN(filename, " - ", 2); len(parts) == 2 {
			display = parts[0]
		}
	}
	if display == "" {
		return true
	}
	return kgArtistNamesCoverDisplay(artists, display)
}

// kugouPublicPlaylistID mirrors kugouPublicPlaylistId.
func kugouPublicPlaylistID(text string) string {
	s := strings.TrimSpace(text)
	n, ok := parseLongLoose(s)
	if !ok || n <= 0 || formatInt(n) != s {
		return ""
	}
	return s
}

func formatInt(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	var digits []byte
	if neg {
		n = -n
	}
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	if neg {
		return "-" + string(digits)
	}
	return string(digits)
}

// parseKugouCatalogPlaylist mirrors parseKugouCatalogPlaylist.
func parseKugouCatalogPlaylist(item map[string]any) *Playlist {
	if item == nil {
		return nil
	}
	id := kgNumericID(kgCatalogText(item, "specialid", "id"))
	if id == "" {
		return nil
	}
	name := kgClean(kgCatalogText(item, "specialname", "name"))
	if name == "" {
		return nil
	}
	cover := kgArtwork(kgCatalogText(item, "imgurl", "cover"))
	creator := kgClean(kgCatalogText(item, "nickname", "username"))
	count := -1
	if n, ok := kgCatalogInt(item, "songcount", "song_count"); ok && n >= 0 {
		count = n
	}
	description := kgClean(kgCatalogText(item, "intro", "description"))
	platform := map[string]string{kugouPlaylistPubKey: "true"}
	if description != "" {
		platform["description"] = description
	}
	return &Playlist{
		ID:           id,
		Name:         name,
		ArtworkURL:   cover,
		TrackCount:   count,
		Owned:        false,
		Writable:     false,
		Favorite:     false,
		CreatorName:  creator,
		Description:  description,
		PlatformData: platform,
	}
}

// parseKugouCatalogAlbum mirrors parseKugouCatalogAlbum(item, artistContext).
func parseKugouCatalogAlbum(item map[string]any, artistContext *ArtistRef) *AlbumRef {
	if item == nil {
		return nil
	}
	albumInfo := objAt(item, "albuminfo")
	if albumInfo == nil {
		albumInfo = objAt(item, "album_info")
	}
	rawID := kgCatalogText(item, "albumid", "album_id", "AlbumID")
	if rawID == "" && albumInfo != nil {
		rawID = kgCatalogText(albumInfo, "id", "album_id")
	}
	id := kgNumericID(rawID)
	if id == "" {
		return nil
	}
	rawName := kgCatalogText(item, "albumname", "album_name", "AlbumName")
	if rawName == "" && albumInfo != nil {
		rawName = kgCatalogText(albumInfo, "name", "album_name")
	}
	name := kgClean(rawName)
	artistName := kgClean(kgCatalogText(item, "singername", "SingerName", "singer_name"))
	artists := parseKugouCatalogArtists(item)
	if len(artists) == 0 && artistContext != nil {
		artists = []ArtistRef{*artistContext}
	}
	if artistName == "" {
		names := make([]string, 0, len(artists))
		for _, a := range artists {
			names = append(names, a.Name)
		}
		artistName = strings.Join(names, " / ")
	}
	rawArtwork := kgCatalogText(item, "imgurl", "Image", "album_img", "cover")
	if rawArtwork == "" && albumInfo != nil {
		rawArtwork = kgCatalogText(albumInfo, "imgurl", "cover")
	}
	if rawArtwork == "" {
		rawArtwork = kgCatalogText(objAt(item, "trans_param"), "union_cover")
	}
	releaseDate := kgCatalogText(item, "publishtime", "publish_date", "PublishDate")
	if len(releaseDate) > 10 {
		releaseDate = releaseDate[:10]
	}
	var songCount *int
	if n, ok := kgCatalogInt(item, "songcount", "song_count"); ok && n > 0 {
		v := n
		songCount = &v
	}
	return &AlbumRef{
		ID:          id,
		Name:        name,
		ArtistName:  artistName,
		ArtworkURL:  kgArtwork(rawArtwork),
		ReleaseDate: releaseDate,
		SongCount:   songCount,
		Artists:     artists,
	}
}

// SongCatalogReferences is the resolved artist/album navigation payload.
type SongCatalogReferences struct {
	Artists         []ArtistRef `json:"artists"`
	Album           *AlbumRef   `json:"album,omitempty"`
	ArtistsComplete bool        `json:"artistsComplete"`
}

// parseKugouCatalogSong mirrors parseKugouCatalogSong.
func parseKugouCatalogSong(item map[string]any, artistContext *ArtistRef, albumContext *AlbumRef) *Song {
	if item == nil {
		return nil
	}
	audio := objAt(item, "audio_info")
	resource := func(keys ...string) string {
		if v := kgCatalogText(item, keys...); v != "" {
			return v
		}
		return kgCatalogText(audio, keys...)
	}
	hashRaw := resource("hash", "FileHash", "file_hash", "filehash", "hash_128", "128hash")
	if !kgHashPattern.MatchString(hashRaw) {
		return nil
	}
	hash := strings.ToUpper(hashRaw)
	filename := kgClean(kgCatalogText(item, "filename", "FileName", "name", "file_name"))
	split := strings.SplitN(filename, " - ", 2)
	titleRaw := kgClean(kgCatalogText(item, "songname", "SongName", "song_name"))
	if titleRaw == "" {
		if len(split) == 2 {
			titleRaw = split[1]
		} else {
			titleRaw = filename
		}
	}
	title := stripAudioFileExtension(titleRaw)
	if title == "" {
		return nil
	}
	explicitArtists := parseKugouCatalogArtists(item)
	displayArtist := kgClean(kgCatalogText(item, "choricsinger", "SingerName", "singername", "singer_name"))
	if displayArtist == "" {
		if len(split) == 2 {
			displayArtist = split[0]
		} else {
			names := make([]string, 0, len(explicitArtists))
			for _, a := range explicitArtists {
				names = append(names, a.Name)
			}
			displayArtist = strings.Join(names, " / ")
		}
	}
	var contexts []ArtistRef
	if artistContext != nil {
		contexts = append(contexts, *artistContext)
	}
	if albumContext != nil {
		contexts = append(contexts, albumContext.Artists...)
	}
	artists := append([]ArtistRef{}, explicitArtists...)
	for _, cand := range contexts {
		if displayArtist == cand.Name {
			artists = append(artists, cand)
			continue
		}
		for _, part := range strings.Split(displayArtist, "、") {
			if strings.TrimSpace(part) == cand.Name {
				artists = append(artists, cand)
				break
			}
		}
	}
	artists = dedupeArtists(artists)

	parsedAlbum := parseKugouCatalogAlbum(item, nil)
	var album *AlbumRef
	if albumContext != nil && (parsedAlbum == nil || parsedAlbum.ID == albumContext.ID) {
		album = albumContext
	} else {
		album = parsedAlbum
	}
	albumAudioID := kgNumericID(kgCatalogText(item, "album_audio_id", "MixSongID", "mixsongid", "AlbumAudioID"))
	artworkRaw := kgCatalogText(item, "Image", "imgurl", "cover", "album_img")
	if artworkRaw == "" {
		artworkRaw = kgCatalogText(objAt(item, "trans_param"), "union_cover")
	}
	artwork := kgArtwork(artworkRaw)
	if artwork == "" && album != nil {
		artwork = album.ArtworkURL
	}
	rawDuration, _ := kgCatalogLong(item, "duration", "Duration", "timelen", "time_length")
	_, hasTimeLen := item["timelen"]
	_, hasTimeLength := item["time_length"]
	duration := rawDuration * 1000
	if hasTimeLen || hasTimeLength {
		duration = rawDuration
	}
	if duration < 0 {
		duration = 0
	}
	privilege := kgCatalogText(item, "privilege", "Privilege", "media_privilege")

	song := &Song{
		Title:          title,
		Artist:         displayArtist,
		DurationMs:     duration,
		Source:         "kugou",
		RemoteID:       hash,
		ArtworkURL:     artwork,
		CatalogArtists: artists,
		CatalogAlbum:   album,
		PlatformData:   map[string]string{},
	}
	if albumAudioID != "" {
		song.ID = albumAudioID
	} else {
		song.ID = stableSha256ID("KUGOU:" + hash)
	}
	if album != nil {
		song.Album = album.Name
		song.AlbumID = album.ID
	}
	trans := objAt(item, "trans_param")
	if n, ok := kgCatalogInt(trans, "sort"); ok {
		song.Track = n
	} else if n, ok := kgCatalogInt(item, "track", "sort"); ok {
		song.Track = n
	}
	song.ensurePlatform()
	song.PlatformData["hash"] = hash
	song.PlatformData["file_hash"] = hash
	song.PlatformData["catalog_artists_complete"] = boolText(kugouCatalogArtistReferencesComplete(item))
	if album != nil {
		song.PlatformData["album_id"] = album.ID
	}
	if albumAudioID != "" {
		song.PlatformData["album_audio_id"] = albumAudioID
	}
	type hashAlias struct {
		key     string
		aliases []string
	}
	for _, spec := range []hashAlias{
		{"hq_hash", []string{"320hash", "HQFileHash", "hq_hash", "hash_320"}},
		{"sq_hash", []string{"sqhash", "SQFileHash", "sq_hash", "hash_flac"}},
		{"res_hash", []string{"hash_high", "ResFileHash", "res_hash", "hash_hires"}},
	} {
		if v := resource(spec.aliases...); kgHashPattern.MatchString(v) {
			song.PlatformData[spec.key] = strings.ToUpper(v)
		}
	}
	for _, key := range []string{"ogg_320_hash", "ogg_128_hash"} {
		if v := kgCatalogText(trans, key); kgHashPattern.MatchString(v) {
			song.PlatformData[key] = strings.ToUpper(v)
		}
	}
	if privilege != "" {
		song.PlatformData["privilege"] = privilege
		song.PlatformData["media_privilege"] = privilege
	}
	fee, _ := kgCatalogLong(item, "fee", "Fee")
	if priv, ok := parseLongLoose(privilege); (ok && priv >= 9) || fee > 0 {
		song.PlatformData["requires_vip"] = "1"
	}
	return song
}

func boolText(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

func kugouCatalogIdentityHashes(song *Song) []string {
	seen := map[string]bool{}
	var out []string
	add := func(raw string) {
		if !kgHashPattern.MatchString(raw) {
			return
		}
		upper := strings.ToUpper(strings.TrimSpace(raw))
		if seen[upper] {
			return
		}
		seen[upper] = true
		out = append(out, upper)
	}
	add(song.RemoteID)
	for _, key := range []string{"hash", "file_hash", "hq_hash", "sq_hash", "res_hash"} {
		add(song.PlatformData[key])
	}
	return out
}

func kugouCatalogIdentityHashSet(song *Song) map[string]bool {
	set := map[string]bool{}
	for _, h := range kugouCatalogIdentityHashes(song) {
		set[h] = true
	}
	return set
}

// kugouCatalogSongIdentityMatches mirrors kugouCatalogSongIdentityMatches.
func kugouCatalogSongIdentityMatches(song *Song, item map[string]any) bool {
	if song == nil || song.Source != "" && song.Source != "kugou" {
		return false
	}
	originalAudioID := kgNumericID(song.PlatformData["album_audio_id"])
	candidateAudioID := kgNumericID(kgCatalogText(item, "MixSongID", "album_audio_id", "mixsongid", "AlbumAudioID"))
	if originalAudioID != "" && candidateAudioID != "" {
		return originalAudioID == candidateAudioID
	}
	var candidateHashes []string
	for _, key := range []string{"hash", "FileHash", "file_hash", "HQFileHash", "SQFileHash", "ResFileHash", "320hash", "sqhash", "hash_high"} {
		if v := kgCatalogText(item, key); kgHashPattern.MatchString(v) {
			candidateHashes = append(candidateHashes, strings.ToUpper(v))
		}
	}
	matched := false
	for _, h := range kugouCatalogIdentityHashes(song) {
		for _, c := range candidateHashes {
			if h == c {
				matched = true
				break
			}
		}
		if matched {
			break
		}
	}
	if !matched {
		return false
	}
	originalAlbumID := kgNumericID(song.PlatformData["album_id"])
	candidateAlbumID := kgNumericID(kgCatalogText(item, "AlbumID", "album_id", "albumid"))
	return originalAlbumID == "" || candidateAlbumID == "" || originalAlbumID == candidateAlbumID
}

// kugouCatalogDetailIdentityMatches mirrors kugouCatalogDetailIdentityMatches.
func kugouCatalogDetailIdentityMatches(song *Song, detail map[string]any) bool {
	if song == nil || detail == nil || (song.Source != "" && song.Source != "kugou") {
		return false
	}
	albumAudioID := kgNumericID(song.PlatformData["album_audio_id"])
	var responseAudioIDs []string
	for _, raw := range arrAt(detail, "album") {
		if obj, ok := raw.(map[string]any); ok {
			if id := kgNumericID(kgCatalogText(obj, "album_audio_id")); id != "" {
				responseAudioIDs = append(responseAudioIDs, id)
			}
		}
	}
	if albumAudioID != "" && len(responseAudioIDs) > 0 {
		for _, id := range responseAudioIDs {
			if id == albumAudioID {
				return true
			}
		}
		return false
	}
	known := kugouCatalogIdentityHashSet(song)
	extra := objAt(detail, "extra")
	var returned []string
	if v := kgCatalogText(detail, "hash", "FileHash"); v != "" {
		returned = append(returned, strings.ToUpper(v))
	}
	for _, key := range []string{"128hash", "320hash", "sqhash", "hash_high"} {
		if v := kgCatalogText(extra, key); v != "" {
			returned = append(returned, strings.ToUpper(v))
		}
	}
	for _, v := range returned {
		if known[v] {
			return true
		}
	}
	return false
}

// kugouCommentAlbumAudioIDFromDetail mirrors kugouCommentAlbumAudioIdFromDetail.
func kugouCommentAlbumAudioIDFromDetail(song *Song, detail map[string]any) string {
	if !kugouCatalogDetailIdentityMatches(song, detail) {
		return ""
	}
	knownAlbum := kgNumericID(song.PlatformData["album_id"])
	if knownAlbum == "" && song.CatalogAlbum != nil {
		knownAlbum = kgNumericID(song.CatalogAlbum.ID)
	}
	var albums []map[string]any
	for _, raw := range arrAt(detail, "album") {
		if obj, ok := raw.(map[string]any); ok {
			albums = append(albums, obj)
		}
	}
	var matching []map[string]any
	if knownAlbum == "" {
		matching = albums
	} else {
		for _, a := range albums {
			if kgNumericID(kgCatalogText(a, "album_id", "albumid")) == knownAlbum {
				matching = append(matching, a)
			}
		}
		if len(matching) == 0 {
			for _, a := range albums {
				if kgNumericID(kgCatalogText(a, "album_id", "albumid")) == "" {
					matching = append(matching, a)
				}
			}
		}
	}
	seen := map[string]bool{}
	var ids []string
	for _, a := range matching {
		if id := kgNumericID(kgCatalogText(a, "album_audio_id")); id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 1 {
		return ids[0]
	}
	return ""
}

// kugouCatalogDetailArtistsComplete mirrors kugouCatalogDetailArtistsComplete.
func kugouCatalogDetailArtistsComplete(song *Song, detail map[string]any, artists []ArtistRef) bool {
	if len(artists) == 0 {
		return false
	}
	fullCredits := kgClean(kgCatalogText(detail, "choricsinger"))
	originalCredits := kgClean(song.Artist)
	if fullCredits == "" && originalCredits == "" {
		return false
	}
	return (fullCredits == "" || kgArtistNamesCoverDisplay(artists, fullCredits)) &&
		(originalCredits == "" || kgArtistNamesCoverDisplay(artists, originalCredits))
}

// parseKugouCatalogReferences mirrors parseKugouCatalogReferences.
func parseKugouCatalogReferences(item map[string]any) SongCatalogReferences {
	return SongCatalogReferences{
		Artists:         parseKugouCatalogArtists(item),
		Album:           parseKugouCatalogAlbum(item, nil),
		ArtistsComplete: kugouCatalogArtistReferencesComplete(item),
	}
}

// selectKugouCatalogMatchedReferences mirrors selectKugouCatalogMatchedReferences.
func selectKugouCatalogMatchedReferences(song *Song, rows []map[string]any) SongCatalogReferences {
	var references []SongCatalogReferences
	for _, row := range rows {
		if kugouCatalogSongIdentityMatches(song, row) {
			references = append(references, parseKugouCatalogReferences(row))
		}
	}
	var allArtists []ArtistRef
	var albums []AlbumRef
	for _, ref := range references {
		allArtists = append(allArtists, ref.Artists...)
		if ref.Album != nil {
			albums = append(albums, *ref.Album)
		}
	}
	artists := dedupeArtists(allArtists)
	keys := map[string]bool{}
	for _, a := range artists {
		keys[a.ID] = true
	}
	albums = dedupeAlbums(albums)
	var singleAlbum *AlbumRef
	if len(albums) == 1 {
		a := albums[0]
		singleAlbum = &a
	}
	complete := false
	if len(keys) > 0 {
		for _, ref := range references {
			if !ref.ArtistsComplete || len(ref.Artists) != len(keys) {
				continue
			}
			same := true
			for _, a := range ref.Artists {
				if !keys[a.ID] {
					same = false
					break
				}
			}
			if same {
				complete = true
				break
			}
		}
	}
	return SongCatalogReferences{Artists: artists, Album: singleAlbum, ArtistsComplete: complete}
}

// parseIntRange: helper for "int or 0".
func intOrZero(n int) int { return n }

// ---------------------------------------------------------------------------
// Catalog endpoints
// ---------------------------------------------------------------------------

func requireArtistID(id string) (string, error) {
	v := kgNumericID(id)
	if v == "" {
		return "", errors.New("缺少有效的酷狗歌手标识，请重新搜索歌手")
	}
	return v, nil
}

func requireAlbumID(id string) (string, error) {
	v := kgNumericID(id)
	if v == "" {
		return "", errors.New("缺少有效的酷狗专辑标识，请重新打开歌曲")
	}
	return v, nil
}

// searchArtists mirrors KugouCatalogProvider.searchArtists.
func (s *service) searchArtists(ctx context.Context, query string, offset, limit int) (SearchResult[ArtistRef], error) {
	empty := SearchResult[ArtistRef]{Items: []ArtistRef{}}
	query = strings.TrimSpace(query)
	if query == "" {
		return empty, nil
	}
	root, err := s.kugouCatalogGet(ctx, "search/singer", map[string]string{"keyword": query})
	if err != nil {
		return empty, err
	}
	rawData, exists := root["data"]
	if !exists || rawData == nil {
		return empty, nil
	}
	rows, ok := rawData.([]any)
	if !ok {
		return empty, errors.New("酷狗返回的歌手搜索资料不完整，请稍后重试")
	}
	var artists []ArtistRef
	for _, raw := range rows {
		if obj, ok := raw.(map[string]any); ok {
			if a := parseKugouCatalogArtist(obj); a != nil {
				artists = append(artists, *a)
			}
		}
	}
	artists = dedupeArtists(artists)
	if len(rows) > 0 && len(artists) == 0 {
		return empty, errors.New("酷狗返回的歌手搜索资料不完整，请稍后重试")
	}
	return kugouCatalogSlice(artists, offset, limit), nil
}

// searchAlbums mirrors KugouCatalogProvider.searchAlbums; requires login.
func (s *service) searchAlbums(ctx context.Context, query string, offset, limit int, cookie string) (SearchResult[AlbumRef], error) {
	empty := SearchResult[AlbumRef]{Items: []AlbumRef{}}
	keyword := strings.TrimSpace(query)
	if keyword == "" {
		zero := int64(0)
		return SearchResult[AlbumRef]{Items: []AlbumRef{}, Total: &zero}, nil
	}
	if _, err := kugouAuth(cookie); err != nil {
		return empty, errors.New("酷狗音乐暂不支持匿名专辑搜索，请先登录")
	}
	start := offset
	if start < 0 {
		start = 0
	}
	size := clampInt(limit, 1, 100)
	root, err := s.searchKugouCatalogAlbums(ctx, keyword, start, size, cookie)
	if err != nil {
		return empty, errors.New("酷狗专辑搜索暂不可用，请确认登录状态后重试")
	}
	page, err := parseKugouAlbumSearchPage(root, start, size)
	if err != nil {
		return empty, err
	}
	return page, nil
}

// parseKugouAlbumSearchPage mirrors parseKugouAlbumSearchPage.
func parseKugouAlbumSearchPage(root map[string]any, offset, limit int) (SearchResult[AlbumRef], error) {
	if err := checkKugouCatalogResponse(root); err != nil {
		return SearchResult[AlbumRef]{}, errors.New("酷狗返回的专辑搜索资料不完整，请稍后重试")
	}
	data := objAt(root, "data")
	if data == nil {
		return SearchResult[AlbumRef]{}, errors.New("酷狗返回的专辑搜索资料不完整，请稍后重试")
	}
	var totalPtr *int64
	if total, ok := kgCatalogInt(data, "total"); ok && total >= 0 {
		v := int64(total)
		totalPtr = &v
	}
	rawLists, hasLists := data["lists"]
	var rows []any
	if hasLists && rawLists != nil {
		arr, ok := rawLists.([]any)
		if !ok {
			return SearchResult[AlbumRef]{}, errors.New("酷狗返回的专辑搜索资料不完整，请稍后重试")
		}
		rows = arr
	} else if totalPtr == nil || *totalPtr != 0 {
		return SearchResult[AlbumRef]{}, errors.New("酷狗返回的专辑搜索资料不完整，请稍后重试")
	}
	start := offset
	if start < 0 {
		start = 0
	}
	size := clampInt(limit, 1, 100)
	skip := start % size
	if skip > len(rows) {
		skip = len(rows)
	}
	selected := rows[skip:]
	var albums []AlbumRef
	for _, raw := range selected {
		if obj, ok := raw.(map[string]any); ok {
			if album := parseKugouCatalogAlbum(obj, nil); album != nil && strings.TrimSpace(album.Name) != "" {
				albums = append(albums, *album)
			}
		}
	}
	albums = dedupeAlbums(albums)
	if len(selected) > 0 && len(albums) == 0 {
		return SearchResult[AlbumRef]{}, errors.New("酷狗返回的专辑搜索资料不完整，请稍后重试")
	}
	end := int64(start + len(selected))
	more := len(selected) > 0
	if totalPtr != nil {
		more = more && end < *totalPtr
	} else {
		more = more && len(rows) >= size
	}
	var nextPtr *int
	if more && end <= int64(^uint(0)>>1) {
		v := int(end)
		nextPtr = &v
	}
	return SearchResult[AlbumRef]{Items: albums, NextOffset: nextPtr, Total: totalPtr}, nil
}

// getArtist mirrors KugouCatalogProvider.getArtist.
func (s *service) getArtist(ctx context.Context, artistID string) (ArtistDetail, error) {
	id, err := requireArtistID(artistID)
	if err != nil {
		return ArtistDetail{}, err
	}
	root, err := s.kugouCatalogGet(ctx, "singer/info", map[string]string{"singerid": id})
	if err != nil {
		return ArtistDetail{}, err
	}
	item := objAt(root, "data")
	parsed := parseKugouCatalogArtist(item)
	if parsed == nil {
		return ArtistDetail{}, errors.New("酷狗暂未返回这位歌手的资料")
	}
	if parsed.ID != id {
		return ArtistDetail{}, errors.New("酷狗返回的歌手资料不匹配，请稍后重试")
	}
	return ArtistDetail{
		Artist: *parsed,
		Intro:  kgClean(kgCatalogText(item, "profile", "intro")),
	}, nil
}

// getArtistSongs mirrors getArtistSongs.
func (s *service) getArtistSongs(ctx context.Context, artistID string, offset, limit int) (SearchResult[Song], error) {
	id, err := requireArtistID(artistID)
	if err != nil {
		return SearchResult[Song]{}, err
	}
	ctxArtist := &ArtistRef{ID: id}
	return kugouPaged(ctx, s, "singer/song", "singerid", id, offset, limit,
		map[string]string{"sorttype": "2"}, nil,
		func(item map[string]any) *Song {
			return parseKugouCatalogSong(item, ctxArtist, nil)
		})
}

// getArtistAlbums mirrors getArtistAlbums.
func (s *service) getArtistAlbums(ctx context.Context, artistID string, offset, limit int) (SearchResult[AlbumRef], error) {
	id, err := requireArtistID(artistID)
	if err != nil {
		return SearchResult[AlbumRef]{}, err
	}
	ctxArtist := &ArtistRef{ID: id}
	return kugouPaged(ctx, s, "singer/album", "singerid", id, offset, limit, nil, nil,
		func(item map[string]any) *AlbumRef {
			return parseKugouCatalogAlbum(item, ctxArtist)
		})
}

// getAlbum mirrors KugouCatalogProvider.getAlbum.
func (s *service) getAlbum(ctx context.Context, albumID string) (AlbumDetail, error) {
	id, err := requireAlbumID(albumID)
	if err != nil {
		return AlbumDetail{}, err
	}
	firstPage, err := s.kugouCatalogGet(ctx, "album/song", map[string]string{
		"albumid": id, "page": "1", "pagesize": "50",
	})
	if err != nil {
		return AlbumDetail{}, err
	}
	root, err := s.kugouCatalogGet(ctx, "album/info", map[string]string{"albumid": id})
	if err != nil {
		return AlbumDetail{}, err
	}
	item := objAt(root, "data")
	parsed := parseKugouCatalogAlbum(item, nil)
	if parsed == nil {
		return AlbumDetail{}, errors.New("酷狗暂未返回这张专辑的资料")
	}
	if parsed.ID != id {
		return AlbumDetail{}, errors.New("酷狗返回的专辑资料不匹配，请稍后重试")
	}
	ctxAlbum := *parsed
	songs, err := kugouPaged(ctx, s, "album/song", "albumid", parsed.ID, 0, 50, nil, firstPage,
		func(item map[string]any) *Song {
			return parseKugouCatalogSong(item, nil, &ctxAlbum)
		})
	if err != nil {
		return AlbumDetail{}, err
	}
	outAlbum := *parsed
	if songs.Total != nil {
		n := int(*songs.Total)
		outAlbum.SongCount = &n
	}
	outAlbum.Intro = kgClean(kgCatalogText(item, "intro", "description"))
	return AlbumDetail{Album: outAlbum, Songs: songs}, nil
}

// getAlbumSongs mirrors getAlbumSongs.
func (s *service) getAlbumSongs(ctx context.Context, albumID string, offset, limit int) (SearchResult[Song], error) {
	id, err := requireAlbumID(albumID)
	if err != nil {
		return SearchResult[Song]{}, err
	}
	ctxAlbum := &AlbumRef{ID: id}
	return kugouPaged(ctx, s, "album/song", "albumid", id, offset, limit, nil, nil,
		func(item map[string]any) *Song {
			return parseKugouCatalogSong(item, nil, ctxAlbum)
		})
}

// searchPlaylists mirrors KugouCatalogProvider.searchPlaylists.
func (s *service) searchPlaylists(ctx context.Context, query string, offset, limit int) (SearchResult[Playlist], error) {
	keyword := strings.TrimSpace(query)
	if keyword == "" {
		zero := int64(0)
		return SearchResult[Playlist]{Items: []Playlist{}, Total: &zero}, nil
	}
	return kugouPaged(ctx, s, "search/special", "keyword", keyword, offset, clampInt(limit, 1, 50),
		map[string]string{"version": "9108", "sver": "2", "filter": "0"}, nil,
		parseKugouCatalogPlaylist)
}

// publicPlaylist mirrors KugouCatalogProvider.publicPlaylist.
func (s *service) publicPlaylist(ctx context.Context, id string) (PlaylistDetail, error) {
	validID := kugouPublicPlaylistID(id)
	if validID == "" {
		return PlaylistDetail{}, errors.New("缺少有效的酷狗公开歌单编号")
	}
	firstPage, err := s.kugouCatalogGet(ctx, "special/song", map[string]string{
		"specialid": validID, "page": "1", "pagesize": "100", "version": "9108", "area_code": "1",
	})
	if err != nil {
		return PlaylistDetail{}, err
	}
	infoRoot, err := s.kugouCatalogGet(ctx, "special/info", map[string]string{"specialid": validID, "version": "9108"})
	if err != nil {
		return PlaylistDetail{}, err
	}
	info := objAt(infoRoot, "data")
	playlist := parseKugouCatalogPlaylist(info)
	if playlist == nil || playlist.ID != validID {
		return PlaylistDetail{}, errors.New("酷狗返回的歌单资料不匹配，请稍后重试")
	}
	extra := map[string]string{"version": "9108", "area_code": "1"}
	page, err := kugouPaged(ctx, s, "special/song", "specialid", validID, 0, 100, extra, firstPage,
		func(item map[string]any) *Song { return parseKugouCatalogSong(item, nil, nil) })
	if err != nil {
		return PlaylistDetail{}, err
	}
	all := append([]Song{}, page.Items...)
	pagesRead := 1
	for page.NextOffset != nil && pagesRead < 10 {
		next := *page.NextOffset
		page, err = kugouPaged(ctx, s, "special/song", "specialid", validID, next, 100, extra, nil,
			func(item map[string]any) *Song { return parseKugouCatalogSong(item, nil, nil) })
		if err != nil {
			return PlaylistDetail{}, err
		}
		if len(page.Items) == 0 {
			break
		}
		all = append(all, page.Items...)
		pagesRead++
	}
	distinct := dedupeSongs(all)
	playlist.TrackCount = len(distinct)
	return PlaylistDetail{Playlist: *playlist, Songs: distinct}, nil
}

// resolveCommentAlbumAudioID mirrors resolveCommentAlbumAudioId(song).
func (s *service) resolveCommentAlbumAudioID(ctx context.Context, song *Song) string {
	if song == nil || (song.Source != "" && song.Source != "kugou") {
		return ""
	}
	hashes := kugouCatalogIdentityHashes(song)
	if len(hashes) == 0 {
		return ""
	}
	root, err := s.kugouCatalogGet(ctx, "song/info", map[string]string{"hash": hashes[0]})
	if err != nil {
		return ""
	}
	detail := objAt(root, "data")
	if detail == nil {
		return ""
	}
	return kugouCommentAlbumAudioIDFromDetail(song, detail)
}

// resolveSongReferences mirrors KugouCatalogProvider.resolveSongReferences.
func (s *service) resolveSongReferences(ctx context.Context, song *Song) (SongCatalogReferences, error) {
	if song == nil || (song.Source != "" && song.Source != "kugou") {
		return SongCatalogReferences{}, errors.New("只能打开歌曲所属平台的歌手和专辑")
	}
	var knownArtists []ArtistRef
	for _, a := range song.CatalogArtists {
		if kgNumericID(a.ID) != "" {
			knownArtists = append(knownArtists, a)
		}
	}
	knownArtists = dedupeArtists(knownArtists)
	knownComplete := len(knownArtists) > 0 && len(knownArtists) == len(song.CatalogArtists) &&
		song.PlatformData["catalog_artists_complete"] == "true"
	var knownAlbum *AlbumRef
	if song.CatalogAlbum != nil && kgNumericID(song.CatalogAlbum.ID) != "" {
		a := *song.CatalogAlbum
		knownAlbum = &a
	} else if albumID := kgNumericID(song.PlatformData["album_id"]); albumID != "" {
		knownAlbum = &AlbumRef{
			ID:         albumID,
			Name:       song.Album,
			ArtistName: song.Artist,
			ArtworkURL: song.ArtworkURL,
			Artists:    knownArtists,
		}
	}
	hashes := kugouCatalogIdentityHashes(song)
	albumAudioID := kgNumericID(song.PlatformData["album_audio_id"])
	if len(hashes) == 0 && albumAudioID == "" {
		return SongCatalogReferences{Artists: knownArtists, Album: knownAlbum, ArtistsComplete: knownComplete}, nil
	}

	var detail map[string]any
	if len(hashes) > 0 {
		if root, err := s.kugouCatalogGet(ctx, "song/info", map[string]string{"hash": hashes[0]}); err == nil {
			if d := objAt(root, "data"); d != nil && kugouCatalogDetailIdentityMatches(song, d) {
				detail = d
			}
		}
	}
	var matchedRefs *SongCatalogReferences
	queryParts := make([]string, 0, 2)
	if strings.TrimSpace(song.Title) != "" {
		queryParts = append(queryParts, strings.TrimSpace(song.Title))
	}
	if strings.TrimSpace(song.Artist) != "" {
		queryParts = append(queryParts, strings.TrimSpace(song.Artist))
	}
	if query := strings.Join(queryParts, " "); query != "" {
		params := map[string]string{
			"keyword":          query,
			"page":             "1",
			"pagesize":         "30",
			"userid":           "-1",
			"clientver":        "2000",
			"platform":         "WebFilter",
			"filter":           "2",
			"iscorrection":     "1",
			"privilege_filter": "0",
			"filter_ver":       "2",
			"appid":            kugouWebAppID,
		}
		searchURL := buildURL(kugouSongSearchURL, params)
		headers := map[string]string{
			"Referer":    "https://www.kugou.com/",
			"User-Agent": kugouWebUA,
		}
		if root, err := s.kugouPublicRaw(ctx, searchURL, headers); err == nil && root != nil {
			if checkKugouCatalogResponse(root) == nil {
				var rows []map[string]any
				for _, raw := range arrAt(objAt(root, "data"), "lists") {
					if obj, ok := raw.(map[string]any); ok {
						rows = append(rows, obj)
					}
				}
				ref := selectKugouCatalogMatchedReferences(song, rows)
				matchedRefs = &ref
			}
		}
	}

	detailArtists := parseKugouCatalogArtists(detail)
	matchedArtists := []ArtistRef{}
	matchedComplete := false
	if matchedRefs != nil {
		matchedArtists = matchedRefs.Artists
		matchedComplete = matchedRefs.ArtistsComplete
	}
	useMatched := len(matchedArtists) > 0 && (matchedComplete || !knownComplete)
	var resolvedArtists []ArtistRef
	complete := false
	switch {
	case useMatched:
		resolvedArtists = matchedArtists
		complete = matchedComplete
	case knownComplete:
		resolvedArtists = knownArtists
		complete = true
	default:
		resolvedArtists = dedupeArtists(append(append([]ArtistRef{}, knownArtists...), detailArtists...))
		if detail != nil && len(resolvedArtists) > 0 {
			complete = kugouCatalogDetailArtistsComplete(song, detail, resolvedArtists)
		}
	}
	album := knownAlbum
	if matchedRefs != nil && matchedRefs.Album != nil {
		album = matchedRefs.Album
	}
	return SongCatalogReferences{Artists: resolvedArtists, Album: album, ArtistsComplete: complete}, nil
}

// kugouPaged is the generic paginator backing singer/song, singer/album,
// album/song, search/special and special/song.
func kugouPaged[T any](
	ctx context.Context,
	s *service,
	path, idKey, id string,
	offset, limit int,
	extra map[string]string,
	prefetched map[string]any,
	parse func(map[string]any) *T,
) (SearchResult[T], error) {
	start := offset
	if start < 0 {
		start = 0
	}
	size := clampInt(limit, 1, 100)
	page := int64(start/size) + 1
	skip := start % size
	load := func(number int64) (map[string]any, error) {
		params := map[string]string{
			idKey:      id,
			"page":     formatInt(number),
			"pagesize": formatInt(int64(size)),
		}
		for k, v := range extra {
			params[k] = v
		}
		root, err := s.kugouCatalogGet(ctx, path, params)
		if err != nil {
			return nil, err
		}
		data := objAt(root, "data")
		if data == nil {
			return nil, errors.New("酷狗列表资料暂时不可用，请稍后重试")
		}
		return data, nil
	}
	var first map[string]any
	if prefetched != nil {
		first = objAt(prefetched, "data")
	} else {
		var err error
		first, err = load(page)
		if err != nil {
			return SearchResult[T]{}, err
		}
	}
	if first == nil {
		return SearchResult[T]{}, errors.New("酷狗列表资料暂时不可用，请稍后重试")
	}
	var totalPtr *int64
	if total, ok := kgCatalogInt(first, "total"); ok {
		if total < 0 {
			total = 0
		}
		v := int64(total)
		totalPtr = &v
	}
	firstRows, ok := first["info"].([]any)
	if !ok {
		return SearchResult[T]{}, errors.New("酷狗返回的列表资料不完整，请稍后重试")
	}
	rows := firstRows
	if skip > 0 && len(firstRows) == size && (totalPtr == nil || page*int64(size) < *totalPtr) {
		nextData, err := load(page + 1)
		if err != nil {
			return SearchResult[T]{}, err
		}
		nextRows, ok := nextData["info"].([]any)
		if !ok {
			return SearchResult[T]{}, errors.New("酷狗返回的列表资料不完整，请稍后重试")
		}
		rows = append(append([]any{}, firstRows...), nextRows...)
	}
	if skip > len(rows) {
		skip = len(rows)
	}
	end := skip + size
	if end > len(rows) {
		end = len(rows)
	}
	selected := rows[skip:end]
	consumed := int64(start) + int64(len(selected))
	const maxInt32 = int64(1<<31 - 1)
	var nextPtr *int
	if len(selected) > 0 && consumed <= maxInt32 {
		if totalPtr != nil {
			if consumed < *totalPtr {
				v := int(consumed)
				nextPtr = &v
			}
		} else if len(selected) == size {
			v := int(consumed)
			nextPtr = &v
		}
	}
	parsed := make([]T, 0, len(selected))
	for _, raw := range selected {
		if obj, ok := raw.(map[string]any); ok {
			if item := parse(obj); item != nil {
				parsed = append(parsed, *item)
			}
		}
	}
	if len(selected) > 0 && len(parsed) == 0 {
		return SearchResult[T]{}, errors.New("酷狗返回的列表资料不完整，请稍后重试")
	}
	return SearchResult[T]{Items: parsed, NextOffset: nextPtr, Total: totalPtr}, nil
}

var _ = http.MethodGet
