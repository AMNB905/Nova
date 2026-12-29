package kg

import "testing"

func TestNormalizeKugouPlaylistImportID(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{
			raw:  "https://m.kugou.com/songlist/gcid_3z16err5az3z0d6/?src_cid=3z16err5az3z0d6&uid=2175596510&chl=message&iszlist=1",
			want: "gcid_3z16err5az3z0d6",
		},
		{raw: "gcid_3z16err5az3z0d6", want: "gcid_3z16err5az3z0d6"},
		{raw: "GCID_3Z16ERR5AZ3Z0D6", want: "gcid_3z16err5az3z0d6"},
		{raw: "collection_3_2175596510_3_0", want: "collection_3_2175596510_3_0"},
		{raw: "12345678", want: "12345678"},
		{raw: "https://www.kugou.com/yy/special/single/123456.html", want: ""},
		{raw: "not-a-playlist", want: ""},
		{raw: "", want: ""},
	}
	for _, tc := range cases {
		if got := normalizeKugouPlaylistImportID(tc.raw); got != tc.want {
			t.Fatalf("normalizeKugouPlaylistImportID(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestKugouGcidCollectionID(t *testing.T) {
	cases := []struct {
		gcid string
		uid  string
		want string
	}{
		{"gcid_3z16err5az3z0d6", "2175596510", "collection_3_2175596510_3_0"},
		{"gcid_3z14e04rdz1z0d4", "2069367733", "collection_3_2069367733_1_0"},
		{"gcid_3z1325v64zcz0fe", "1999085064", "collection_3_1999085064_12_0"},
		{"gcid_3z10orin2zgz00c", "1875461107", "collection_3_1875461107_16_0"},
	}
	for _, tc := range cases {
		if got := kugouGcidCollectionID(tc.gcid, tc.uid); got != tc.want {
			t.Fatalf("kugouGcidCollectionID(%q, %q) = %q, want %q", tc.gcid, tc.uid, got, tc.want)
		}
	}
	if got := kugouGcidCollectionID("gcid_3z16err5az3z0d6", ""); got != "" {
		t.Fatalf("missing uid should not resolve, got %q", got)
	}
	if got := kugouGcidCollectionID("collection_3_2175596510_3_0", "2175596510"); got != "" {
		t.Fatalf("collection id should not be treated as gcid, got %q", got)
	}
}

func TestParseKugouSharePayload(t *testing.T) {
	raw := []byte(`<html><script>
window.$output = {"info":{"listinfo":{"name":"A","pic":"http:\/\/c1.kgimg.com\/stdmusic\/{size}\/cover.jpg","intro":"","list_create_userid":2175596510,"list_create_username":"AM","count":1},"songs":[{"hash":"5FDCE1652FFF0F2B556E149BE6AFA29D","name":"P.W.W.画风风 - you (混音版Bootleg)","singerinfo":[{"name":"P.W.W.画风风"}],"mixsongid":266314782,"album_id":38403713,"timelen":93768,"album_name":"温柔"}]}};
</script></html>`)
	listInfo, rows, err := parseKugouSharePayload(raw)
	if err != nil {
		t.Fatalf("parseKugouSharePayload error: %v", err)
	}
	if got := kgCatalogText(listInfo, "list_create_userid"); got != "2175596510" {
		t.Fatalf("uid = %q", got)
	}
	if len(rows) != 1 {
		t.Fatalf("preview rows = %d, want 1", len(rows))
	}
	playlist := kugouImportedPlaylist("gcid_3z16err5az3z0d6", listInfo, "collection_3_2175596510_3_0")
	if playlist.Name != "A" || playlist.CreatorName != "AM" || playlist.TrackCount != 1 {
		t.Fatalf("unexpected playlist meta: %+v", playlist)
	}
	if playlist.ArtworkURL != "https://c1.kgimg.com/stdmusic/1500/cover.jpg" {
		t.Fatalf("artwork = %q", playlist.ArtworkURL)
	}
	if playlist.PlatformData["global_collection_id"] != "collection_3_2175596510_3_0" ||
		playlist.PlatformData["gcid"] != "gcid_3z16err5az3z0d6" {
		t.Fatalf("platform data = %+v", playlist.PlatformData)
	}
	songs := songsFromKugouRows(rows)
	if len(songs) != 1 {
		t.Fatalf("songs = %d, want 1", len(songs))
	}
	song := songs[0]
	if song.Title != "you (混音版Bootleg)" || song.Artist != "P.W.W.画风风" || song.RemoteID != "5FDCE1652FFF0F2B556E149BE6AFA29D" {
		t.Fatalf("unexpected song: %+v", song)
	}
	if song.PlatformData["album_audio_id"] != "266314782" || song.PlatformData["album_id"] != "38403713" {
		t.Fatalf("unexpected song platform data: %+v", song.PlatformData)
	}
	if song.DurationMs != 93768 {
		t.Fatalf("duration = %d", song.DurationMs)
	}
}
