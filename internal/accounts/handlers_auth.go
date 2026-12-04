package accounts

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

var usernameRe = regexp.MustCompile(`^[a-z0-9_]{3,32}$`)

const storeGuard = "<?php exit; ?>\n"

// readSystemStore reads <DataDir>/system/<name>.json (or the guarded .php
// variant written by the System panel).
func (h *handler) readSystemStore(name string) map[string]any {
	base := filepath.Join(h.dataDir, "system", name)
	for _, p := range []string{strings.TrimSuffix(base, ".json") + ".php", base} {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		text := string(raw)
		if strings.HasPrefix(text, storeGuard) {
			text = text[len(storeGuard):]
		}
		if m := jsonMap([]byte(text)); m != nil {
			return m
		}
	}
	return nil
}

func defaultPublicRelease() map[string]any {
	return map[string]any{
		"versionCode":             1,
		"versionName":             "1.0",
		"notes":                   "",
		"apkUrl":                  "",
		"sha256":                  "",
		"force":                   false,
		"minSupportedVersionCode": 1,
	}
}

// ---------------------------------------------------------------------------
// config / announcements / update
// ---------------------------------------------------------------------------

func (h *handler) handleConfig(w http.ResponseWriter, r *http.Request) {
	baseURL := ""
	refresh := 30
	cloudLibrary, downloads := true, true
	if h.d.Cfg != nil {
		baseURL = h.d.Cfg.Accounts.APIBaseURL
		if h.d.Cfg.Accounts.AnnouncementRefreshMinutes > 0 {
			refresh = h.d.Cfg.Accounts.AnnouncementRefreshMinutes
		}
		cloudLibrary = h.d.Cfg.Accounts.CloudLibrary
		downloads = h.d.Cfg.Accounts.Downloads
	}
	if baseURL == "" {
		baseURL = h.mediaBase(r) + h.accountBasePath(r)
	}
	h.ok(w, r, map[string]any{
		"revision": 1,
		"config": map[string]any{
			"apiBaseUrl":                 baseURL,
			"announcementRefreshMinutes": refresh,
			"features": map[string]any{
				"cloudLibrary": cloudLibrary,
				"downloads":    downloads,
			},
		},
	})
}

func (h *handler) handleAnnouncements(w http.ResponseWriter, r *http.Request) {
	stored := h.readSystemStore("notices.json")
	version := intVal(stored["version"])
	now := time.Now()
	items := make([]map[string]any, 0)
	for _, item := range asSlice(stored["items"]) {
		m := asMap(item)
		if m == nil {
			continue
		}
		if !boolDefault(m["enabled"], true) {
			continue
		}
		if start := str(m, "startAt"); start != "" {
			if ts, ok := parseLooseTime(start); ok && ts.After(now) {
				continue
			}
		}
		if end := str(m, "endAt"); end != "" {
			if ts, ok := parseLooseTime(end); ok && ts.Before(now) {
				continue
			}
		}
		items = append(items, m)
	}
	sort.SliceStable(items, func(i, j int) bool {
		return intVal(items[i]["sort"]) < intVal(items[j]["sort"])
	})
	list := make([]any, 0, len(items))
	for _, item := range items {
		list = append(list, item)
	}
	h.ok(w, r, map[string]any{
		"revision": version,
		"items":    list,
	})
}

func (h *handler) handleUpdate(w http.ResponseWriter, r *http.Request) {
	release := defaultPublicRelease()
	if stored := h.readSystemStore("release.json"); stored != nil {
		for k, v := range stored {
			release[k] = v
		}
	}
	current := parsePageInt(r.URL.Query().Get("versionCode"), 0)
	versionCode := intVal(release["versionCode"])
	minSupported := intVal(release["minSupportedVersionCode"])
	force := boolVal(release["force"]) || current < minSupported
	h.ok(w, r, map[string]any{
		"updateAvailable": current < versionCode,
		"force":           force,
		"release":         release,
	})
}

// ---------------------------------------------------------------------------
// register / login / logout
// ---------------------------------------------------------------------------

func (h *handler) handleRegister(w http.ResponseWriter, r *http.Request) {
	h.authFlow(w, r, true)
}

func (h *handler) handleLogin(w http.ResponseWriter, r *http.Request) {
	h.authFlow(w, r, false)
}

func (h *handler) authFlow(w http.ResponseWriter, r *http.Request, register bool) {
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	username := strings.ToLower(strings.TrimSpace(str(input, "username")))
	password := phpString(input["password"])
	if !usernameRe.MatchString(username) || len(password) < 8 || len(password) > 128 {
		h.fail(w, r, http.StatusBadRequest,
			"Username must be 3-32 letters, digits or underscores; password must be 8-128 characters")
		return
	}
	ctx := r.Context()
	user, err := h.userByUsername(ctx, username)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	if register {
		if user != nil {
			h.fail(w, r, http.StatusConflict, "Username already exists")
			return
		}
		hash, err := hashPassword(password)
		if err != nil {
			h.failInternal(w, r, err)
			return
		}
		uid := randomHex(16)
		listenID := strings.ToUpper(randomHex(5))
		tx, err := h.db.BeginTx(ctx, nil)
		if err != nil {
			h.failInternal(w, r, err)
			return
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO users (uid, username, nickname, avatar, bio, profile_theme, status_emoji,
				status_text, status_cover, status_song, status_lyric, banner, wallpaper, listen_id,
				last_active_at, password_hash, created_at, history_public)
			 VALUES (?, ?, ?, '', '', 'aurora', '🎧', '', '', '', '', '', '', ?, UTC_TIMESTAMP(3), ?, UTC_TIMESTAMP(3), 1)`,
			uid, username, username, listenID, hash); err != nil {
			if isDuplicateKey(err) {
				h.fail(w, r, http.StatusConflict, "Username already exists")
				return
			}
			h.failInternal(w, r, err)
			return
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO library_meta (uid, revision, updated_at) VALUES (?, 0, ?) ON DUPLICATE KEY UPDATE uid = uid",
			uid, nowISO()); err != nil {
			h.failInternal(w, r, err)
			return
		}
		if err := tx.Commit(); err != nil {
			h.failInternal(w, r, err)
			return
		}
		user, err = h.userByID(ctx, uid)
		if err != nil || user == nil {
			h.failInternal(w, r, err)
			return
		}
	} else {
		if user == nil || !verifyPassword(user.passwordHash, password) {
			h.fail(w, r, http.StatusUnauthorized, "Invalid username or password")
			return
		}
		if user.banned {
			h.fail(w, r, http.StatusUnauthorized, "Account disabled")
			return
		}
	}
	token, err := h.issueToken(ctx, user.uid)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	data, err := h.publicUser(ctx, user, nil)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"token": token, "user": data})
}

func (h *handler) handleLogout(w http.ResponseWriter, r *http.Request) {
	if h.requireUser(w, r) == nil {
		return
	}
	token := h.bearerToken(r)
	if _, err := h.db.ExecContext(r.Context(), "DELETE FROM sessions WHERE token_hash = ?", tokenHash(token)); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{})
}

func boolDefault(v any, def bool) bool {
	if v == nil {
		return def
	}
	return boolVal(v)
}
