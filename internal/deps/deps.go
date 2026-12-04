// Package deps carries the process-wide dependencies shared by the HTTP
// modules. Every source module receives exactly this struct, which keeps the
// packages decoupled from each other and from main.
package deps

import (
	"database/sql"
	"net/http"

	"ammusic/internal/cache"
	"ammusic/internal/config"
	"ammusic/internal/cookie"
	"ammusic/internal/monitor"
	"ammusic/internal/security"
	"ammusic/internal/upstream"
)

type Deps struct {
	Cfg     *config.Config
	KV      cache.KV
	DB      *sql.DB // nil when no MySQL DSN is configured
	Up      *upstream.Client
	Guard   *security.Guard
	Cookies *cookie.Store
	Monitor *monitor.Monitor

	// RawHTTP is a plain client for endpoints that need byte-exact responses
	// (cover proxy, audio streaming) rather than JSON.
	RawHTTP *http.Client
}
