package cookie

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"ammusic/internal/cache"
)

func TestNormalizeCommonFormatsAndExactRequiredKeys(t *testing.T) {
	cases := []struct{ name, raw, want string }{
		{"header", "\uFEFF Cookie: MUSIC_U=offline=a; __csrf=x\r\n", "MUSIC_U=offline=a; __csrf=x"},
		{"set-cookie", "Set-Cookie: MUSIC_U=offline; Path=/; HttpOnly\nSet-Cookie: __csrf=x; Secure", "MUSIC_U=offline; __csrf=x"},
		{"netscape", "# Netscape HTTP Cookie File\n#HttpOnly_.example.test\tTRUE\t/\tTRUE\t0\tMUSIC_U\toffline=a\n.example.test\tTRUE\t/\tFALSE\t0\t__csrf\tx", "MUSIC_U=offline=a; __csrf=x"},
		{"duplicate", "MUSIC_U=first; __csrf=x; MUSIC_U=last", "MUSIC_U=last; __csrf=x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NormalizeFor(WY, tc.raw)
			if err != nil || got != tc.want {
				t.Fatalf("normalize got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
	for _, raw := range []string{"NOT_MUSIC_U=offline", "MUSIC_U=; other=x", "MUSIC_U=bad\x00value", "MUSIC_U=bad\x7fvalue", "Bad Name=value", "MUSIC_U=" + strings.Repeat("x", MaxSecretBytes)} {
		if _, err := NormalizeFor(WY, raw); !errors.Is(err, ErrInvalid) {
			t.Errorf("invalid input accepted: %q", raw[:min(len(raw), 40)])
		}
	}
	for _, name := range []string{QQ, WY, WYQR, QS, BD} {
		v := Validate(name, "")
		if v.Network || v.Validity != "unknown" || v.Mode != "local" || v.FormatValid {
			t.Fatalf("incorrect local verification: %+v", v)
		}
	}
	if Validate(QS, "not_sessionid=offline").FormatValid {
		t.Fatal("substring session key accepted")
	}
	if !Validate(BD, `{"uid":"42","token":"offline","devId":"test-device"}`).FormatValid {
		t.Fatal("structured bodian credential rejected")
	}
}

func TestMaskNeverLeaksShortOrLongValues(t *testing.T) {
	for _, raw := range []string{"MUSIC_U=short", "MUSIC_U=offline-secret-value-1234"} {
		masked := MaskCookie(raw)
		if !strings.Contains(masked, "MUSIC_U=********") || strings.Contains(masked, "short") || strings.Contains(masked, "offline") || strings.Contains(masked, "1234") {
			t.Fatalf("unsafe mask: %q", masked)
		}
	}
}

func TestStorePriorityPersistenceMetadataAndReset(t *testing.T) {
	ctx := context.Background()
	kv := cache.NewMemory()
	defer kv.Close()
	dir := t.TempDir()
	s := New(kv, dir)
	s.SetDefault(WY, "MUSIC_U=configuration")
	if got := s.Get(ctx, WY); got != "MUSIC_U=configuration" {
		t.Fatal("configuration fallback missing")
	}
	if err := os.WriteFile(filepath.Join(dir, WY+".txt"), []byte("Cookie: MUSIC_U=legacy-file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := s.Get(ctx, WY); got != "MUSIC_U=legacy-file" {
		t.Fatalf("file priority: %q", got)
	}
	if _, err := kv.Get(ctx, s.key(WY)); !errors.Is(err, cache.ErrNotFound) {
		t.Fatal("read unexpectedly absorbed legacy file into KV")
	}
	_ = kv.Set(ctx, s.key(WY), "MUSIC_U=legacy-kv", 0)
	if got := s.Get(ctx, WY); got != "MUSIC_U=legacy-kv" {
		t.Fatalf("legacy KV priority: %q", got)
	}
	first, err := s.SaveDetailed(ctx, WY, "MUSIC_U=managed")
	if err != nil || !first.Managed || !first.Persisted || first.UpdatedAt == 0 || first.Version == "" {
		t.Fatalf("save metadata: %+v, %v", first, err)
	}
	// Durable records win over old raw values, including when Redis is flushed
	// or unavailable and a new process starts with a fresh memory KV.
	_ = kv.Set(ctx, s.key(WY), "MUSIC_U=stale", 0)
	restarted := New(nil, dir)
	restarted.SetDefault(WY, "MUSIC_U=configuration")
	out, err := restarted.Resolve(ctx, WY)
	if err != nil || out.Value != first.Value || out.Version != first.Version {
		t.Fatalf("restart did not recover managed record: %+v %v", out, err)
	}
	reset, err := restarted.Reset(ctx, WY)
	if err != nil || reset.Managed || reset.Value != "MUSIC_U=configuration" || reset.Version == first.Version {
		t.Fatalf("reset: %+v %v", reset, err)
	}
	_ = os.WriteFile(filepath.Join(dir, WY+".txt"), []byte("MUSIC_U=stale-file"), 0o600)
	after := New(kv, dir)
	after.SetDefault(WY, "MUSIC_U=configuration")
	if got := after.Get(ctx, WY); got != "MUSIC_U=configuration" {
		t.Fatalf("reset resurrected a stale value: %q", got)
	}
	if _, _, ok := after.GetRaw(ctx, WY); ok {
		t.Fatal("reset reported as a managed override")
	}
}

type failedKV struct{ cache.KV }

func TestRepeatedAtomicReplaceAndWindowsFailurePreservesCredential(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := New(nil, dir)
	first, err := s.SaveDetailed(ctx, WY, "MUSIC_U=offline-first")
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.SaveDetailed(ctx, WY, "MUSIC_U=offline-second")
	if err != nil || second.Version == first.Version || New(nil, dir).Get(ctx, WY) != second.Value {
		t.Fatalf("existing-file replacement failed: %+v %v", second, err)
	}
	if runtime.GOOS != "windows" {
		return
	}
	// Windows refuses replacing a destination carrying FILE_ATTRIBUTE_READONLY.
	// The atomic writer must never delete the old destination to make it work.
	path := filepath.Join(dir, WY+".json")
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(path, 0o600)
	if _, err := s.SaveDetailed(ctx, WY, "MUSIC_U=offline-rejected"); !errors.Is(err, ErrPersistence) {
		t.Fatalf("readonly target error = %v", err)
	}
	out, err := New(nil, dir).Resolve(ctx, WY)
	if err != nil || out.Value != second.Value || out.Version != second.Version {
		t.Fatalf("failed replacement damaged old canonical: %+v %v", out, err)
	}
	matches, err := filepath.Glob(filepath.Join(dir, ".credential-*.tmp"))
	if err != nil || len(matches) != 0 {
		t.Fatalf("failed write left temporary secrets: %v %v", matches, err)
	}
}

func (failedKV) Set(context.Context, string, string, time.Duration) error {
	return errors.New("offline KV")
}

func TestSaveFailureDoesNotReportSuccessOrReplaceKV(t *testing.T) {
	ctx := context.Background()
	kv := cache.NewMemory()
	defer kv.Close()
	_ = kv.Set(ctx, "cookie:"+WY, "MUSIC_U=old", 0)
	blocker := filepath.Join(t.TempDir(), "regular-file")
	if err := os.WriteFile(blocker, []byte("block directory creation"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := New(kv, filepath.Join(blocker, "cookies"))
	if _, err := s.SaveDetailed(ctx, WY, "MUSIC_U=new"); !errors.Is(err, ErrPersistence) {
		t.Fatalf("write failure = %v", err)
	}
	if got, _ := kv.Get(ctx, s.key(WY)); got != "MUSIC_U=old" {
		t.Fatalf("failed file commit changed live KV: %q", got)
	}
	noDisk := New(failedKV{kv}, "")
	if _, err := noDisk.SaveDetailed(ctx, WY, "MUSIC_U=new"); !errors.Is(err, ErrPersistence) {
		t.Fatalf("KV-only failure = %v", err)
	}
	// Disk is authoritative; a failed cache synchronization is visible as a
	// warning and cannot prevent the local runtime from using durable data.
	durable := New(failedKV{kv}, t.TempDir())
	out, err := durable.SaveDetailed(ctx, WY, "MUSIC_U=durable")
	if err != nil || !out.Persisted || len(out.Warnings) == 0 || durable.Get(ctx, WY) != out.Value {
		t.Fatalf("disk commit + cache failure: %+v %v", out, err)
	}
}

func TestCorruptCanonicalFailsClosedAndResetStillCommits(t *testing.T) {
	ctx := context.Background()
	kv := cache.NewMemory()
	defer kv.Close()
	dir := t.TempDir()
	s := New(kv, dir)
	if _, err := s.SaveDetailed(ctx, WY, "MUSIC_U=offline-valid"); err != nil {
		t.Fatal(err)
	}
	_ = kv.Set(ctx, s.key(WY), "MUSIC_U=offline-stale", 0)
	if err := os.WriteFile(filepath.Join(dir, WY+".json"), []byte("broken JSON"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := s.Get(ctx, WY); got != "" {
		t.Fatal("corrupt authority fell through to a stale credential")
	}
	if _, err := s.Resolve(ctx, WY); !errors.Is(err, ErrPersistence) {
		t.Fatalf("corrupt canonical error: %v", err)
	}
	s.SetDefault(WY, "invalid configuration")
	out, err := s.Reset(ctx, WY)
	if err != nil || out.Managed || out.Value != "" || len(out.Warnings) == 0 {
		t.Fatalf("committed reset with invalid fallback: %+v %v", out, err)
	}
	fresh := New(kv, dir)
	if got := fresh.Get(ctx, WY); got != "" {
		t.Fatal("reset resurrected old mirrors")
	}
}

func TestAtomicRecordsSurviveConcurrentSavesAndEscapedMaximum(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := New(nil, dir)
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.SaveDetailed(ctx, WY, "MUSIC_U=offline"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if out, err := New(nil, dir).Resolve(ctx, WY); err != nil || out.Value != "MUSIC_U=offline" {
		t.Fatalf("concurrent record: %+v %v", out, err)
	}
	large := "MUSIC_U=" + strings.Repeat("&", MaxSecretBytes-len("MUSIC_U="))
	if _, err := s.SaveDetailed(ctx, WY, large); err != nil {
		t.Fatal(err)
	}
	if got := New(nil, dir).Get(ctx, WY); got != large {
		t.Fatal("escaped maximum credential did not round trip")
	}
}

func TestSyncConvergesNewestRecordAndDropsLegacyKey(t *testing.T) {
	dir := t.TempDir()
	kv := cache.NewMemory()
	ctx := context.Background()
	// Simulate a panel save that reached the file while KV was down: the file
	// holds the newest record and the legacy raw key still holds the old value.
	s := New(kv, dir)
	if _, err := s.SaveDetailed(ctx, WY, "MUSIC_U=newer-value; __csrf=x"); err != nil {
		t.Fatalf("save: %v", err)
	}
	if err := kv.Del(ctx, s.recordKey(WY)); err != nil {
		t.Fatalf("drop versioned mirror: %v", err)
	}
	if err := kv.Set(ctx, s.key(WY), "MUSIC_U=stale-value; __csrf=x", 0); err != nil {
		t.Fatalf("seed legacy key: %v", err)
	}
	if got := s.Get(ctx, WY); !strings.Contains(got, "newer-value") {
		t.Fatalf("file record should win, got %q", got)
	}
	for _, err := range s.Sync(ctx) {
		t.Fatalf("sync: %v", err)
	}
	if raw, err := kv.Get(ctx, s.recordKey(WY)); err != nil || !strings.Contains(raw, "newer-value") {
		t.Fatalf("versioned mirror not converged: %q, %v", raw, err)
	}
	if raw, err := kv.Get(ctx, s.key(WY)); err == nil && raw != "" {
		t.Fatalf("legacy key must be removed, got %q", raw)
	}
	// A later reader on a fresh store still resolves the new value from KV.
	fresh := New(kv, "")
	if got := fresh.Get(ctx, WY); !strings.Contains(got, "newer-value") {
		t.Fatalf("kv-only store resolved %q", got)
	}
}
