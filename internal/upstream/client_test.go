package upstream

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"ammusic/internal/config"
)

func TestDoBoundsUpstreamResponseBodies(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/large" {
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			_, _ = w.Write(bytes.Repeat([]byte("x"), 33))
			return
		}
		_, _ = w.Write(bytes.Repeat([]byte("y"), 32))
	}))
	defer server.Close()

	client := New(config.UpstreamConfig{
		ConnectTimeout:   time.Second,
		RequestTimeout:   time.Second,
		MaxIdlePerHost:   2,
		MaxConnsPerHost:  2,
		MaxResponseBytes: 32,
	})
	response, err := client.Do(context.Background(), Request{URL: server.URL + "/small"})
	if err != nil || response == nil || len(response.Body) != 32 {
		t.Fatalf("small response = %#v, %v; want 32 bytes", response, err)
	}
	if _, err := client.Do(context.Background(), Request{URL: server.URL + "/large"}); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("large response error = %v; want ErrResponseTooLarge", err)
	}
}
