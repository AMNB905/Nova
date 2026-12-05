package bd

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"ammusic/internal/cookie"
)

func TestManagedCredentialsAreConsumedAcrossInstancesAndReset(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "credentials.json")
	baseline := []byte(`{"uid":"42","token":"offline-deployment","devId":"offline-device"}`)
	if err := os.WriteFile(path, baseline, 0o600); err != nil {
		t.Fatal(err)
	}
	runtime := newCredStore(path)
	if got := runtime.Creds(); got == nil || got.Token != "offline-deployment" {
		t.Fatal("deployment credential missing")
	}
	out, err := SaveCredentials(ctx, path, `{"uid":"43","token":"offline-managed","devId":"offline-new-device"}`)
	if err != nil || !out.Managed || !out.Persisted || out.Version == "" || out.UpdatedAt == 0 {
		t.Fatalf("save metadata: %+v %v", out, err)
	}
	if got := runtime.Creds(); got == nil || got.UID != "43" || got.Token != "offline-managed" {
		t.Fatal("existing runtime did not consume admin override")
	}
	if got := newCredStore(path).Creds(); got == nil || got.Token != "offline-managed" {
		t.Fatal("restart did not recover admin override")
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != string(baseline) {
		t.Fatal("save modified the deployment fallback")
	}
	if _, err := ResetCredentials(ctx, path); err != nil {
		t.Fatal(err)
	}
	if got := runtime.Creds(); got == nil || got.Token != "offline-deployment" {
		t.Fatal("reset did not restore deployment fallback")
	}
	// The independent push endpoint uses credStore.Save and must publish into
	// the same authority rather than silently changing only the fallback file.
	if err := runtime.Save(&Credentials{UID: "44", Token: "offline-push"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if out, err := CredentialSnapshot(ctx, path); err != nil || out.Value != `{"uid":"44","token":"offline-push"}` {
		t.Fatalf("push adapter diverged: %+v %v", out, err)
	}
}

func TestCredentialAdapterRejectsInvalidValuesAndNoFallbackReset(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "credentials.json")
	for _, raw := range []string{`{"uid":"42"}`, `{"uid":"42","token":""}`, `{"uid":"42","token":"bad\nvalue"}`} {
		if _, err := SaveCredentials(ctx, path, raw); err == nil {
			t.Fatal("invalid structured credential accepted")
		}
	}
	if _, err := SaveCredentials(ctx, path, `{"uid":"42","token":"offline"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := ResetCredentials(ctx, path); err != nil {
		t.Fatal(err)
	}
	if got := newCredStore(path).Creds(); got != nil {
		t.Fatal("missing baseline resurrected a credential")
	}
	if result := cookie.Validate(cookie.BD, `{"uid":"42","token":"offline"}`); !result.FormatValid || result.Network || result.Validity != "unknown" {
		t.Fatalf("local credential validation: %+v", result)
	}
}
