package qq

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ammusic/internal/config"
	"ammusic/internal/deps"
	"ammusic/internal/upstream"
)

func testServer() *server {
	cfg := config.UpstreamConfig{}
	return &server{d: &deps.Deps{Up: upstream.New(cfg)}}
}

func TestCdnHostPrefersSipList(t *testing.T) {
	data, ok := decodeObj([]byte(`{"sip":["http://aqqmusic.tc.qq.com/","http://sjy6.stream.qqmusic.qq.com/"]}`))
	if !ok {
		t.Fatal("decode sip failed")
	}
	if got := cdnHost(data); got != "http://aqqmusic.tc.qq.com/" {
		t.Fatalf("cdnHost = %q", got)
	}
	empty, _ := decodeObj([]byte(`{}`))
	if got := cdnHost(empty); got != "https://ws.stream.qqmusic.qq.com/" {
		t.Fatalf("fallback cdnHost = %q", got)
	}
}

// QQ answers shortened filenames ("M500<mid>.mp3"), so matching must go by prefix.
func TestPickPurlURLMatchesShortenedFilename(t *testing.T) {
	data, ok := decodeObj([]byte(`{"sip":["http://aqqmusic.tc.qq.com/"]}`))
	if !ok {
		t.Fatal("decode data failed")
	}
	raw, ok := decodeObj([]byte(`{"midurlinfo":[
		{"filename":"M500003KUOtt4LN4cW.mp3","purl":"M500003KUOtt4LN4cW.mp3?vkey=m"},
		{"filename":"RS0200300.ogg","purl":"RS0200300.ogg?vkey=dead"}
	]}`))
	if !ok {
		t.Fatal("decode info failed")
	}
	infos := jarr(raw.get("midurlinfo"))
	if got := pickPurlURL(data, infos, []string{"M500"}); got != "http://aqqmusic.tc.qq.com/M500003KUOtt4LN4cW.mp3?vkey=m" {
		t.Fatalf("pickPurlURL = %q", got)
	}
	if got := pickPurlURL(data, infos, []string{"F000"}); got != "" {
		t.Fatalf("pickPurlURL should miss, got %q", got)
	}
}

// A purl that exists but points at a dead file must be skipped in favour of a
// playable one; the dead "RS02" placeholder is the classic offender.
func TestPickPlayableURLSkipsDeadLink(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "M500") {
			w.Header().Set("Content-Type", "audio/mpeg")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("ID3\x04\x00"))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"errorcode":-46628,"errormsg":"file not exist"}`))
	}))
	defer srv.Close()

	data, ok := decodeObj([]byte(`{"sip":["` + srv.URL + `/"]}`))
	if !ok {
		t.Fatal("decode data failed")
	}
	raw, ok := decodeObj([]byte(`{"midurlinfo":[
		{"filename":"RS0200300.ogg","purl":"RS0200300.ogg?vkey=dead"},
		{"filename":"M500003KUOtt4LN4cW.mp3","purl":"M500003KUOtt4LN4cW.mp3?vkey=ok"}
	]}`))
	if !ok {
		t.Fatal("decode info failed")
	}
	infos := jarr(raw.get("midurlinfo"))
	got := testServer().pickPlayableURL(context.Background(), data, infos, []string{"M500", "RS02"})
	want := srv.URL + "/M500003KUOtt4LN4cW.mp3?vkey=ok"
	if got != want {
		t.Fatalf("pickPlayableURL = %q, want %q", got, want)
	}
}

func TestPickPlayableURLGivesUpWhenEverythingIsDead(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	data, _ := decodeObj([]byte(`{"sip":["` + srv.URL + `/"]}`))
	raw, _ := decodeObj([]byte(`{"midurlinfo":[
		{"filename":"RS0200300.ogg","purl":"RS0200300.ogg?vkey=dead"},
		{"filename":"M5000x.mp3","purl":"M5000x.mp3?vkey=dead2"}
	]}`))
	infos := jarr(raw.get("midurlinfo"))
	if got := testServer().pickPlayableURL(context.Background(), data, infos, []string{"M500", "RS02"}); got != "" {
		t.Fatalf("pickPlayableURL = %q, want empty", got)
	}
}

func TestQualityPrefixesAlwaysReturnFullChain(t *testing.T) {
	chain := qualityPrefixesFor("auto")
	if len(chain) == 0 || chain[0] != "AI00" {
		t.Fatalf("auto chain should start at lossless, got %v", chain)
	}
	for _, want := range []string{"AI00", "F000", "M800", "M500"} {
		if !containsStr(chain, want) {
			t.Fatalf("auto chain missing %q: %v", want, chain)
		}
	}
	flac := qualityPrefixesFor("flac")
	if len(flac) == 0 || flac[0] != "AI00" {
		t.Fatalf("flac chain should start at lossless, got %v", flac)
	}
	if !containsStr(flac, "M500") {
		t.Fatalf("flac chain should still fall back to M500, got %v", flac)
	}
}
