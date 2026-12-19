package bd

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ammusic/internal/config"
	"ammusic/internal/deps"
)

// TestLiveBodianModule exercises the full Bodian module against the real
// upstream. It is opt-in so normal CI never touches network or accounts:
//
//	BD_LIVE=1 go test ./internal/source/bd -run TestLiveBodianModule -v
//
// Optional: BD_LIVE_CREDENTIALS=<path> and BD_LIVE_CHECKIN=1.
func TestLiveBodianModule(t *testing.T) {
	if strings.TrimSpace(os.Getenv("BD_LIVE")) != "1" {
		t.Skip("set BD_LIVE=1 to run live Bodian smoke test")
	}
	srcCred := strings.TrimSpace(os.Getenv("BD_LIVE_CREDENTIALS"))
	if srcCred == "" {
		srcCred = filepath.Clean(filepath.Join("..", "..", "..", "data", "bodian", "credentials.json"))
	}
	rawCred, err := os.ReadFile(srcCred)
	if err != nil {
		t.Skipf("live credentials not available: %v", err)
	}
	dir := t.TempDir()
	credPath := filepath.Join(dir, "credentials.json")
	if err := os.WriteFile(credPath, rawCred, 0o600); err != nil {
		t.Fatal(err)
	}
	adminPath := filepath.Join(dir, "admin_token.txt")
	if err := os.WriteFile(adminPath, []byte("test-admin-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Bodian.CredentialsFile = credPath
	cfg.Bodian.AdminTokenFile = adminPath
	s := newService(&deps.Deps{Cfg: cfg})
	c := s.creds.Creds()
	if c == nil {
		t.Fatal("live credentials failed to load")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	// 1. Session refresh
	sess := s.sessionFor(ctx, c, true)
	if !sess.LoggedIn || sess.UserID != c.UID {
		t.Fatalf("session=%+v uid=%s", sess, c.UID)
	}
	t.Logf("session: uid=%s nickname=%s vipKnown=%v vipType=%d updated=%s", sess.UserID, sess.Nickname, sess.VIPKnown, sess.VIPType, sess.UpdatedAt)

	// 2. Search songs / artists / albums / playlists
	songs, total, err := s.searchSongsWin(ctx, c, "周杰伦 晴天", 0, 10)
	if err != nil || len(songs) == 0 {
		t.Fatalf("search songs: n=%d total=%v err=%v", len(songs), total, err)
	}
	var target Song
	for _, sg := range songs {
		if strings.Contains(sg.Artist, "周杰伦") && strings.Contains(sg.Title, "晴天") {
			target = sg
			break
		}
	}
	if target.ID == "" {
		target = songs[0]
	}
	t.Logf("target song: id=%s title=%s artist=%s album=%s durationMs=%d artwork=%s", target.ID, target.Title, target.Artist, target.Album, target.DurationMs, target.ArtworkURL)

	artists, _, err := s.searchArtistsWin(ctx, c, "周杰伦", 0, 5)
	if err != nil || len(artists) == 0 {
		t.Fatalf("search artists: n=%d err=%v", len(artists), err)
	}
	artistDetail, err := s.getArtistWin(ctx, c, artists[0].ID)
	if err != nil || artistDetail.Artist.Name == "" {
		t.Fatalf("artist detail: %+v err=%v", artistDetail, err)
	}
	artistSongs, _, err := s.getArtistSongsWin(ctx, c, artists[0].ID, 1, 5)
	if err != nil || len(artistSongs) == 0 {
		t.Fatalf("artist songs: n=%d err=%v", len(artistSongs), err)
	}
	artistAlbums, _, err := s.getArtistAlbumsWin(ctx, c, artists[0].ID, 1, 5)
	if err != nil || len(artistAlbums) == 0 {
		t.Fatalf("artist albums: n=%d err=%v", len(artistAlbums), err)
	}
	t.Logf("artist: %s %s songs=%d albums=%d introLen=%d", artistDetail.Artist.ID, artistDetail.Artist.Name, len(artistSongs), len(artistAlbums), len(artistDetail.Intro))

	albums, _, err := s.searchAlbumsWin(ctx, c, "叶惠美", 0, 5)
	if err != nil || len(albums) == 0 {
		t.Fatalf("search albums: n=%d err=%v", len(albums), err)
	}
	albumDetail, intro, err := s.getAlbumWin(ctx, c, albums[0].ID)
	if err != nil || albumDetail.Name == "" {
		t.Fatalf("album detail: %+v err=%v", albumDetail, err)
	}
	albumSongs, _, err := s.getAlbumSongsWin(ctx, c, albums[0].ID, 1, 5)
	if err != nil || len(albumSongs) == 0 {
		t.Fatalf("album songs: n=%d err=%v", len(albumSongs), err)
	}
	t.Logf("album: %s %s songs=%d introLen=%d", albumDetail.ID, albumDetail.Name, len(albumSongs), len(intro))

	pls, _, err := s.searchPlaylistsWin(ctx, c, "周杰伦", 0, 5)
	if err != nil || len(pls) == 0 {
		t.Fatalf("search playlists: n=%d err=%v", len(pls), err)
	}
	chosenPL := pls[0]
	for _, pl := range pls {
		if pl.TrackCount > 0 && pl.TrackCount <= 250 {
			chosenPL = pl
			break
		}
	}
	publicPL, err := s.loadPublicPlaylist(ctx, c, chosenPL.ID, 0)
	if err != nil || len(publicPL.Songs) == 0 {
		t.Fatalf("public playlist %s: songs=%d err=%v", chosenPL.ID, len(publicPL.Songs), err)
	}
	t.Logf("public playlist: %s name=%s songs=%d effectiveSource=%d", publicPL.ID, publicPL.Name, len(publicPL.Songs), publicPL.EffectiveSource)

	// 3. Song info + stream (LOSSLESS + STANDARD)
	info, err := s.getSongWin(ctx, c, target.ID)
	if err != nil || info.ID != target.ID {
		t.Fatalf("song info: %+v err=%v", info, err)
	}
	track, err := s.resolveBodianStream(ctx, c, target.ID, QualityLossless, true, info)
	if err != nil {
		t.Fatalf("stream lossless: %v", err)
	}
	if !strings.HasPrefix(track.URL, "https://") || track.ResolvedQuality != string(QualityLossless) || track.IsTrial {
		t.Fatalf("stream lossless invalid: %+v", track)
	}
	t.Logf("stream lossless: format=%s bitrate=%d durationMs=%d urlHost=%s", track.Format, track.Bitrate, track.DurationMs, urlHost(track.URL))
	stdTrack, err := s.resolveBodianStream(ctx, c, target.ID, QualityStandard, true, info)
	if err != nil || stdTrack.ResolvedQuality != string(QualityStandard) {
		t.Fatalf("stream standard: %+v err=%v", stdTrack, err)
	}
	t.Logf("stream standard: format=%s bitrate=%d durationMs=%d", stdTrack.Format, stdTrack.Bitrate, stdTrack.DurationMs)

	// 4. Legacy lyrics endpoint + KRC word timing
	bp := newParser(s, c)
	lr, err := bp.lyrics(ctx, float64(mustInt64(t, target.ID)), target.Title, target.Artist)
	if err != nil || lr == nil {
		t.Fatalf("lyrics: %v err=%v", lr, err)
	}
	if strings.TrimSpace(lr.LRC) == "" || strings.TrimSpace(lr.LRCX) == "" {
		t.Fatalf("lyrics empty lrcLen=%d lrcxLen=%d", len(lr.LRC), len(lr.LRCX))
	}
	if lr.WordTimedLyrics == "" || lr.WordTimingFormat != "KRC" {
		t.Logf("warning: no KRC produced (lrcx has tags=%v)", strings.Contains(lr.LRCX, "<"))
	} else if !strings.Contains(lr.WordTimedLyrics, "<") {
		t.Fatalf("krc output lacks tags: %q", lr.WordTimedLyrics[:min(len(lr.WordTimedLyrics), 120)])
	}
	t.Logf("lyrics: lrc=%d lrcx=%d krc=%d lines=%d", len(lr.LRC), len(lr.LRCX), len(lr.WordTimedLyrics), len(lr.Lines))

	// 5. Comments hot
	comments, err := s.loadComments(ctx, c, target.ID, 1, 5)
	if err != nil {
		t.Fatalf("comments hot: %v", err)
	}
	if len(comments.Entries) != 5 || comments.Total < 5 || !comments.HasMore || comments.NextPage != 2 {
		t.Fatalf("comments page1 unexpected: entries=%d total=%d hasMore=%v next=%d", len(comments.Entries), comments.Total, comments.HasMore, comments.NextPage)
	}
	comments2, err := s.loadComments(ctx, c, target.ID, 2, 5)
	if err != nil || len(comments2.Entries) != 5 {
		t.Fatalf("comments page2: len=%d err=%v", len(comments2.Entries), err)
	}
	if comments2.Entries[0].ID == comments.Entries[0].ID {
		t.Fatalf("comments pagination did not advance: id=%d", comments2.Entries[0].ID)
	}
	for _, a := range comments.Entries {
		for _, b := range comments2.Entries {
			if a.ID == b.ID {
				t.Fatalf("comments page overlap id=%d", a.ID)
			}
		}
	}
	t.Logf("comments: entries=%d total=%d hasMore=%v page2First=%d", len(comments.Entries), comments.Total, comments.HasMore, comments2.Entries[0].ID)

	// 6. Daily recommendations
	daily, err := s.loadDailySongs(ctx, c)
	if err != nil || len(daily.Songs) == 0 {
		t.Fatalf("daily: songs=%d err=%v", len(daily.Songs), err)
	}
	t.Logf("daily: songs=%d source=%s first=%s-%s", len(daily.Songs), daily.Source, daily.Songs[0].Title, daily.Songs[0].Artist)

	// 7. Account playlists + temp playlist lifecycle
	accountPLs, err := s.loadPlaylists(ctx, c)
	if err != nil {
		t.Fatalf("account playlists: %v", err)
	}
	favCount := 0
	for _, pl := range accountPLs {
		if pl.Favorite {
			favCount++
		}
	}
	t.Logf("account playlists: count=%d favorite=%d", len(accountPLs), favCount)

	temp := fmt.Sprintf("nova-bd-probe-%d", time.Now().Unix())
	created, err := s.createPlaylist(ctx, c, temp)
	if err != nil {
		t.Fatalf("create playlist: %v", err)
	}
	deleted := false
	defer func() {
		if !deleted {
			if derr := s.deletePlaylist(context.Background(), c, created.ID); derr != nil {
				t.Logf("cleanup temp playlist failed: %v", derr)
			}
		}
	}()
	t.Logf("created playlist: %s raw=%s", created.ID, created.RawID)
	desc := "nova probe desc"
	edited, err := s.editPlaylist(ctx, c, created.ID, temp+"-2", &desc)
	if err != nil || edited.Name != temp+"-2" || edited.Description != desc {
		t.Fatalf("edit playlist: %+v err=%v", edited, err)
	}
	if err := s.mutatePlaylistSongs(ctx, c, created.ID, []int64{mustInt64(t, target.ID)}, true); err != nil {
		t.Fatalf("add song to playlist: %v", err)
	}
	detail, err := s.loadAccountPlaylistSongs(ctx, c, created.ID, 0)
	if err != nil {
		t.Fatalf("load account playlist songs: %v", err)
	}
	foundTrack := false
	for _, sg := range detail.Songs {
		if sg.ID == target.ID {
			foundTrack = true
			break
		}
	}
	if !foundTrack {
		t.Fatalf("temp playlist missing added song %s; songs=%d", target.ID, len(detail.Songs))
	}
	if err := s.mutatePlaylistSongs(ctx, c, created.ID, []int64{mustInt64(t, target.ID)}, false); err != nil {
		t.Fatalf("remove song from playlist: %v", err)
	}
	if err := s.deletePlaylist(ctx, c, created.ID); err != nil {
		t.Fatalf("delete playlist: %v", err)
	}
	deleted = true
	t.Logf("temp playlist lifecycle ok")

	// 8. Read-only state queries
	if _, err := s.likeState(ctx, c, target.ID); err != nil {
		t.Fatalf("like state: %v", err)
	}
	if _, err := s.collectState(ctx, c, BDPlaylistAlbum, albums[0].ID); err != nil {
		t.Fatalf("collect state: %v", err)
	}
	if collectedAlbums, err := s.loadCollectedAlbums(ctx, c); err != nil {
		t.Fatalf("collected albums: %v", err)
	} else {
		t.Logf("collected albums: %d", len(collectedAlbums))
	}
	if followed, err := s.loadFollowedArtists(ctx, c); err != nil {
		t.Fatalf("followed artists: %v", err)
	} else {
		t.Logf("followed artists: %d", len(followed))
	}

	// 9. QR login creation/polling/image (no phone scan performed)
	ticket, err := s.createBodianQR(ctx)
	if err != nil {
		t.Fatalf("qr create: %v", err)
	}
	if ticket.TicketID == "" || !strings.HasPrefix(ticket.Content, "https://bodian-oia.kuwo.cn/") {
		t.Fatalf("qr ticket invalid: %+v", ticket)
	}
	png, err := s.qrPNG(ticket.TicketID)
	if err != nil || len(png) < 100 || !strings.HasPrefix(string(png[:4]), "\x89PNG") {
		t.Fatalf("qr png invalid len=%d err=%v", len(png), err)
	}
	qrStatus, err := s.checkBodianQR(ctx, ticket.TicketID)
	if err != nil || qrStatus.Status != "waiting" {
		t.Fatalf("qr check: %+v err=%v", qrStatus, err)
	}
	t.Logf("qr: ticket=%s contentLen=%d pngBytes=%d status=%s", ticket.TicketID, len(ticket.Content), len(png), qrStatus.Status)

	// 10. Check-in status; optional manual claim via BD_LIVE_CHECKIN=1
	status := s.checkInStatusSnapshot()
	if !status.LoggedIn || status.UserID != c.UID {
		t.Fatalf("checkin status=%+v", status)
	}
	t.Logf("checkin status: day=%s confirmed=%v message=%s", status.Day, status.Confirmed, status.Message)
	if os.Getenv("BD_LIVE_CHECKIN") == "1" {
		res, err := s.claimBodianBenefit(ctx)
		t.Logf("checkin claim: %+v err=%v", res, err)
		if err != nil || !res.Confirmed {
			t.Fatalf("checkin claim failed: %+v err=%v", res, err)
		}
	}

	// 11. HTTP routes (new + legacy contract preservation)
	assertRoute := func(method, path, body string, wantStatus int, admin bool) map[string]any {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if admin {
			req.Header.Set("X-BD-Token", "test-admin-token")
		}
		rec := httptest.NewRecorder()
		s.handle(rec, req)
		if rec.Code != wantStatus {
			t.Fatalf("%s %s status=%d want=%d body=%s", method, path, rec.Code, wantStatus, rec.Body.String())
		}
		root, derr := decodeObj(rec.Body.Bytes())
		if derr != nil {
			t.Fatalf("%s %s invalid json: %v body=%s", method, path, derr, rec.Body.String())
		}
		return root
	}

	root := assertRoute(http.MethodGet, "/bd/api/session", "", 200, false)
	if sess2 := jObj(root, "data"); sess2 == nil || !jBool(sess2, "loggedIn") {
		t.Fatalf("GET /api/session=%v", root)
	}
	root = assertRoute(http.MethodGet, "/bd/api/search/songs?keyword=%E5%91%A8%E6%9D%B0%E4%BC%A6%20%E6%99%B4%E5%A4%A9&size=2", "", 200, false)
	items := jArray(jObj(root, "data"), "items")
	if len(items) == 0 || len(items) > 2 {
		t.Fatalf("GET /api/search/songs items=%d root=%v", len(items), root)
	}
	root = assertRoute(http.MethodGet, "/bd/api/stream?musicId="+target.ID+"&quality=LOSSLESS&strict=1", "", 200, false)
	streamData := jObj(root, "data")
	if streamData == nil || jText(streamData, "resolvedQuality") != "LOSSLESS" || jText(streamData, "url") == "" {
		t.Fatalf("GET /api/stream=%v", root)
	}
	root = assertRoute(http.MethodGet, "/bd/api/checkin/status", "", 200, false)
	if jObj(root, "data") == nil {
		t.Fatalf("GET /api/checkin/status=%v", root)
	}
	// Legacy endpoints keep their original contract for Nova <= 0.8.x.
	root = assertRoute(http.MethodGet, "/bd/api/search?keyword=%E5%91%A8%E6%9D%B0%E4%BC%A6%20%E6%99%B4%E5%A4%A9&size=2", "", 200, false)
	if legacyItems, ok := root["data"].([]any); !ok || len(legacyItems) == 0 {
		t.Fatalf("legacy /api/search should return data array: %v", root)
	}
	root = assertRoute(http.MethodGet, "/bd/api/lyrics?musicId="+target.ID+"&name="+target.Title+"&artist="+target.Artist, "", 200, false)
	if jObj(root, "data") == nil {
		t.Fatalf("legacy /api/lyrics=%v", root)
	}
	// QR endpoints require the admin header.
	assertRoute(http.MethodGet, "/bd/api/qr/create", "", 403, false)
	root = assertRoute(http.MethodGet, "/bd/api/qr/create", "", 200, true)
	qticket := jText(jObj(root, "data"), "ticket")
	if qticket == "" {
		t.Fatalf("admin qr create=%v", root)
	}
	qrReq := httptest.NewRequest(http.MethodGet, "/bd/api/qr/image?ticket="+qticket, nil)
	qrReq.Header.Set("X-BD-Token", "test-admin-token")
	qrRec := httptest.NewRecorder()
	s.handle(qrRec, qrReq)
	if qrRec.Code != 200 || !strings.HasPrefix(qrRec.Header().Get("Content-Type"), "image/png") || qrRec.Body.Len() < 100 {
		t.Fatalf("qr image status=%d ctype=%s len=%d", qrRec.Code, qrRec.Header().Get("Content-Type"), qrRec.Body.Len())
	}
	root = assertRoute(http.MethodGet, "/bd/api/qr/check?ticket="+qticket, "", 200, true)
	if jText(jObj(root, "data"), "status") != "waiting" {
		t.Fatalf("admin qr check=%v", root)
	}
	t.Logf("http routes ok")
}

func mustInt64(t *testing.T, s string) int64 {
	t.Helper()
	var n int64
	if _, err := fmt.Sscan(strings.TrimSpace(s), &n); err != nil || n <= 0 {
		t.Fatalf("not a positive int64: %q", s)
	}
	return n
}

func urlHost(raw string) string {
	if i := strings.Index(raw, "://"); i >= 0 {
		rest := raw[i+3:]
		if j := strings.IndexAny(rest, "/?#"); j >= 0 {
			return rest[:j]
		}
		return rest
	}
	return ""
}
