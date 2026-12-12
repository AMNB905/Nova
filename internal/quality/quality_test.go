package quality

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestClassifyUsesMeasuredBitrate(t *testing.T) {
	cases := []struct {
		ext  string
		bps  int64
		want string
	}{
		{"flac", 2_300_000, "hires"},
		{"flac", 900_000, "flac"},
		{"mp3", 320_000, "320"},
		{"mp3", 128_000, "128"},
		{"m4a", 68_000, "aac"},
		{"mp3", 20_000, "aac"},
	}
	for _, c := range cases {
		if got := Classify(c.ext, c.bps); got != c.want {
			t.Fatalf("Classify(%q,%d)=%q want %q", c.ext, c.bps, got, c.want)
		}
	}
}

func TestEffectiveBPSCatchesTrialClip(t *testing.T) {
	// 30 seconds of a 320k file sold as a preview of a 240s song.
	trial := EffectiveBPS(1_200_000, 240)
	if trial >= 240_000 {
		t.Fatalf("trial bitrate=%d, want well below 320k", trial)
	}
	full := EffectiveBPS(9_600_000, 240)
	if full != 320_000 {
		t.Fatalf("full bitrate=%d want 320000", full)
	}
}

func TestFinalizeOrderAndAuto(t *testing.T) {
	got := Finalize([]Tier{
		{Quality: "128", Available: true, Playable: true},
		{Quality: "flac", Available: false, Playable: true, Trial: true},
		{Quality: "320", Available: true, Playable: true},
	})
	if len(got) != 4 || got[0].Quality != "flac" || got[1].Quality != "320" || got[2].Quality != "128" {
		t.Fatalf("unexpected order: %+v", got)
	}
	auto := got[3]
	if auto.Quality != "auto" || !auto.Available || !auto.Playable {
		t.Fatalf("auto tier: %+v", auto)
	}
}

func TestParseTargets(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/api/quality/probe?items=qq:a,wy:1,qq:a", nil)
	got, err := parseTargets(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].source != "qq" || got[1].id != "1" {
		t.Fatalf("targets=%+v", got)
	}
	if _, err := parseTargets(httptest.NewRequest(http.MethodGet, "/api/quality/probe?items=bad", nil)); err == nil {
		t.Fatal("malformed item accepted")
	}
	if _, err := parseTargets(httptest.NewRequest(http.MethodGet, "/api/quality/probe", nil)); err == nil {
		t.Fatal("empty target accepted")
	}
}

func TestProbeCDNParsesContentRange(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "bytes=0-1023" {
			t.Errorf("Range=%q", r.Header.Get("Range"))
		}
		w.Header().Set("Content-Range", "bytes 0-1023/9600000")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(make([]byte, 1024))
	}))
	defer srv.Close()

	got := ProbeCDN(context.Background(), srv.Client(), srv.URL, "https://example.com/")
	if !got.OK || got.Total != 9_600_000 || got.Sample != 1024 {
		t.Fatalf("cdn=%+v", got)
	}
}

func TestProbeUnknownSource(t *testing.T) {
	res, err := Probe(context.Background(), nil, "nope", "1")
	if err == nil || res.Error == "" {
		t.Fatalf("unknown source should fail: %+v", res)
	}
}

func TestProbeTimeoutContextIsHonored(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer cancel()
	// ProbeCDN against a black-hole URL should return an error rather than hang
	// past the context.
	u := (&url.URL{Scheme: "http", Host: "127.0.0.1:1", Path: "/"}).String()
	started := time.Now()
	got := ProbeCDN(ctx, &http.Client{}, u, "")
	if time.Since(started) > 2*time.Second {
		t.Fatalf("probe ignored context: %v", time.Since(started))
	}
	if got.OK {
		t.Fatalf("unreachable URL marked OK")
	}
}
