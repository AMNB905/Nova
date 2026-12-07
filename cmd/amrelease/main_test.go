package main

import (
	"bytes"
	"context"
	"debug/pe"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"ammusic/internal/release"
)

// Enough PE/COFF metadata for the signer to distinguish the target on any OS.
func peFixture(t *testing.T, machine uint16) []byte {
	t.Helper()
	var b bytes.Buffer
	dos := make([]byte, 128)
	copy(dos, "MZ")
	dos[0x3c] = byte(len(dos))
	b.Write(dos)
	b.WriteString("PE\x00\x00")
	opt := pe.OptionalHeader64{Magic: 0x20b}
	header := pe.FileHeader{Machine: machine, Characteristics: pe.IMAGE_FILE_EXECUTABLE_IMAGE, SizeOfOptionalHeader: uint16(binary.Size(opt))}
	if err := binary.Write(&b, binary.LittleEndian, header); err != nil {
		t.Fatal(err)
	}
	opt.NumberOfRvaAndSizes = uint32(len(opt.DataDirectory))
	if err := binary.Write(&b, binary.LittleEndian, opt); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestSigningCommand(t *testing.T) {
	base := t.TempDir()
	keys := filepath.Join(base, "keys")
	if err := run([]string{"keygen", "-dir", keys}); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"keygen", "-dir", keys}); err == nil {
		t.Fatal("overwrote existing keys")
	}
	exe := filepath.Join(base, "input.exe")
	published := filepath.Join(base, "publish")
	args := []string{"sign", "-key", filepath.Join(keys, "private.pem"), "-version", "v1", "-exe", exe, "-out", published}
	for _, tc := range []struct {
		name  string
		data  []byte
		valid bool
	}{
		{"non-PE", []byte("invalid input"), false},
		{"arm64", peFixture(t, pe.IMAGE_FILE_MACHINE_ARM64), false},
		{"amd64", peFixture(t, pe.IMAGE_FILE_MACHINE_AMD64), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(exe, tc.data, 0600); err != nil {
				t.Fatal(err)
			}
			err := run(args)
			if (err == nil) != tc.valid {
				t.Fatalf("sign: %v", err)
			}
			if !tc.valid {
				if _, err := os.Stat(filepath.Join(published, "v1")); !os.IsNotExist(err) {
					t.Fatalf("published invalid input: %v", err)
				}
				return
			}
			srv := httptest.NewTLSServer(http.FileServer(http.Dir(published)))
			defer srv.Close()
			original := http.DefaultTransport
			http.DefaultTransport = srv.Client().Transport
			defer func() { http.DefaultTransport = original }()
			key := filepath.Join(keys, "public.pem")
			root := filepath.Join(base, "versions")
			p, err := release.Stage(context.Background(), srv.URL, key, root, "v1")
			if err != nil {
				t.Fatal(err)
			}
			if got, err := release.VerifyLocal(key, root, "v1"); err != nil || got != p {
				t.Fatalf("offline verification: %q %v", got, err)
			}
			if err := run(args); err == nil {
				t.Fatal("overwrote published version")
			}
		})
	}
}
