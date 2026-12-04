// Package upload implements the deployment receiver (PHP /Music/Upload.php):
// token protected multipart / JSON file uploads, listing and deletion.
package upload

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"ammusic/internal/deps"
	"ammusic/internal/httpx"
)

const (
	maxFileBytes    = 10 * 1024 * 1024
	maxRequestBytes = 32 * 1024 * 1024
	maxBatchFiles   = 200
)

type uploader struct {
	d    *deps.Deps
	root string
}

// Register mounts /Upload.php plus a read-only view of the upload root.
func Register(mux *http.ServeMux, d *deps.Deps) error {
	u := &uploader{d: d, root: uploadRoot(d)}
	mux.HandleFunc("/Upload.php", u.handle)
	mux.HandleFunc("/uploads/", u.serveFile)
	return nil
}

func uploadRoot(d *deps.Deps) string {
	if d != nil && d.Cfg != nil {
		if p := strings.TrimSpace(d.Cfg.UploadDir); p != "" {
			return p
		}
		dataDir := d.Cfg.DataDir
		if dataDir == "" {
			dataDir = "data"
		}
		return filepath.Join(dataDir, "uploads")
	}
	return filepath.Join("data", "uploads")
}

func respond(w http.ResponseWriter, status int, v any) {
	httpx.JSON(w, status, v)
}

func respondErr(w http.ResponseWriter, status, code int, msg string) {
	respond(w, status, map[string]any{"code": code, "message": msg})
}

// readBody returns the (possibly cached) request body.
func readBody(r *http.Request) ([]byte, bool) {
	if b := httpx.Body(r); b != nil {
		if len(b) > maxRequestBytes {
			return nil, true
		}
		return b, false
	}
	if r.Body == nil {
		return nil, false
	}
	defer r.Body.Close()
	b, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBytes+1))
	if err != nil {
		return nil, false
	}
	if len(b) > maxRequestBytes {
		return nil, true
	}
	return b, false
}

// configuredToken returns the effective token, mirroring the PHP constant and
// upload_token.php override.
func (u *uploader) configuredToken() string {
	if u.d == nil || u.d.Cfg == nil {
		return ""
	}
	return strings.TrimSpace(u.d.Cfg.UploadToken)
}

func (u *uploader) tokenMissing(token string) bool {
	switch token {
	case "", "AMTK6", "CHANGE_ME_set_a_long_random_token":
		return true
	}
	return false
}

// requireToken validates X-Upload-Token > ?token= > body token.
func (u *uploader) requireToken(w http.ResponseWriter, r *http.Request, raw []byte) bool {
	token := u.configuredToken()
	if u.tokenMissing(token) {
		respondErr(w, http.StatusServiceUnavailable, 503,
			"Upload token 未配置：请修改 Upload.php 中的 UPLOAD_TOKEN 或新建 upload_token.php")
		return false
	}
	given := r.Header.Get("X-Upload-Token")
	if given == "" {
		given = r.URL.Query().Get("token")
	}
	if given == "" {
		var body map[string]any
		if len(raw) > 0 && json.Unmarshal(raw, &body) == nil {
			if s, ok := body["token"].(string); ok {
				given = s
			}
		}
	}
	if subtle.ConstantTimeCompare([]byte(token), []byte(given)) != 1 {
		respondErr(w, http.StatusUnauthorized, 401, "Invalid upload token")
		return false
	}
	return true
}

var driveRe = regexp.MustCompile(`^[A-Za-z]:/`)

// normalizePath mirrors the PHP path rules; the error message is returned to
// the client with its PHP status code.
func normalizePath(raw string) (string, int, string) {
	p := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	if p == "" {
		return "", 400, "非法路径"
	}
	if p[0] == '/' || driveRe.MatchString(p) {
		return "", 400, "非法路径"
	}
	parts := make([]string, 0, 4)
	for _, seg := range strings.Split(p, "/") {
		switch seg {
		case "", ".":
			continue
		case "..":
			return "", 400, "禁止路径跳转"
		}
		parts = append(parts, seg)
	}
	norm := strings.Join(parts, "/")
	if norm == "" {
		return "", 400, "路径为空"
	}
	if norm == "Upload.php" || norm == "upload_token.php" {
		return "", 403, "禁止覆盖部署文件"
	}
	return norm, 0, ""
}

type deployed struct {
	Path  string `json:"path"`
	OK    bool   `json:"ok"`
	Bytes int    `json:"bytes,omitempty"`
	Error string `json:"error,omitempty"`
}

// writeDeployed writes atomically (tmp + rename) under the upload root.
func (u *uploader) writeDeployed(rel string, content []byte) deployed {
	dest := filepath.Join(u.root, filepath.FromSlash(rel))
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return deployed{Path: rel, Error: "目录创建失败"}
	}
	tmp := filepath.Join(dir, "."+filepath.Base(dest)+"."+randomSuffix()+".tmp")
	if err := os.WriteFile(tmp, content, 0o644); err != nil {
		return deployed{Path: rel, Error: "写入失败"}
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp)
		return deployed{Path: rel, Error: "落盘失败"}
	}
	_ = os.Chmod(dest, 0o644)
	return deployed{Path: rel, OK: true, Bytes: len(content)}
}

func randomSuffix() string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(b)
}

func (u *uploader) handle(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	action := r.URL.Query().Get("action")
	if action == "" {
		action = "upload"
	}
	if action == "ping" {
		respond(w, http.StatusOK, map[string]any{
			"code":    0,
			"ok":      true,
			"service": "AMBFQ-Upload",
			"php":     runtime.Version(),
			"time":    time.Now().UTC().Format("2006-01-02T15:04:05+00:00"),
		})
		return
	}

	raw, tooLarge := readBody(r)
	if tooLarge {
		respondErr(w, http.StatusRequestEntityTooLarge, 413, "Request too large")
		return
	}
	if !u.requireToken(w, r, raw) {
		return
	}

	switch action {
	case "list":
		u.list(w)
	case "delete":
		u.delete(w, raw)
	default:
		u.upload(w, r, raw)
	}
}

type fileEntry struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
	MTime int64  `json:"mtime"`
}

func (u *uploader) list(w http.ResponseWriter) {
	root := filepath.Clean(u.root)
	var files []fileEntry
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if rel == "Upload.php" || rel == "upload_token.php" ||
			strings.HasPrefix(rel, "data/") || strings.HasPrefix(rel, "avatars/") {
			return nil
		}
		info, statErr := d.Info()
		if statErr != nil {
			return nil
		}
		files = append(files, fileEntry{Path: rel, Bytes: info.Size(), MTime: info.ModTime().Unix()})
		return nil
	})
	if err != nil {
		respondErr(w, http.StatusInternalServerError, 500, "目录读取失败")
		return
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	if files == nil {
		files = []fileEntry{}
	}
	respond(w, http.StatusOK, map[string]any{"code": 0, "count": len(files), "files": files})
}

func (u *uploader) delete(w http.ResponseWriter, raw []byte) {
	var body map[string]any
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &body)
	}
	rawPath, _ := body["path"].(string)
	rel, code, msg := normalizePath(rawPath)
	if code != 0 {
		respondErr(w, code, code, msg)
		return
	}
	dest := filepath.Join(u.root, filepath.FromSlash(rel))
	info, err := os.Stat(dest)
	if err != nil || info.IsDir() {
		respondErr(w, http.StatusNotFound, 404, "文件不存在")
		return
	}
	if err := os.Remove(dest); err != nil {
		respondErr(w, http.StatusInternalServerError, 500, "删除失败")
		return
	}
	respond(w, http.StatusOK, map[string]any{"code": 0, "deleted": rel})
}

func (u *uploader) upload(w http.ResponseWriter, r *http.Request, raw []byte) {
	ct := r.Header.Get("Content-Type")
	mt, params, err := mime.ParseMediaType(ct)
	if err == nil && strings.HasPrefix(mt, "multipart/") && params["boundary"] != "" {
		u.uploadMultipart(w, raw, params["boundary"])
		return
	}

	var body struct {
		Files []struct {
			Path string `json:"path"`
			Data string `json:"data"`
		} `json:"files"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &body) != nil || body.Files == nil {
		respondErr(w, http.StatusBadRequest, 400, "缺少上传内容：请提供 multipart file/path 或 JSON files")
		return
	}
	if len(body.Files) > maxBatchFiles {
		respondErr(w, http.StatusBadRequest, 400, "单次最多 200 个文件")
		return
	}
	okList := make([]deployed, 0, len(body.Files))
	errList := make([]deployed, 0)
	for _, f := range body.Files {
		if f.Path == "" {
			continue
		}
		rel, code, msg := normalizePath(f.Path)
		if code != 0 {
			respondErr(w, code, code, msg)
			return
		}
		content, decErr := base64.StdEncoding.DecodeString(f.Data)
		if decErr != nil {
			errList = append(errList, deployed{Path: rel, Error: "base64 解码失败"})
			continue
		}
		if len(content) > maxFileBytes {
			errList = append(errList, deployed{Path: rel, Error: "超过单文件 10MB 上限"})
			continue
		}
		res := u.writeDeployed(rel, content)
		if res.OK {
			okList = append(okList, res)
		} else {
			errList = append(errList, res)
		}
	}
	respond(w, http.StatusOK, map[string]any{"code": 0, "deployed": okList, "errors": errList})
}

func (u *uploader) uploadMultipart(w http.ResponseWriter, raw []byte, boundary string) {
	reader := multipart.NewReader(bytes.NewReader(raw), boundary)

	var files []struct {
		name string
		path string
		data []byte
	}
	var paths []string
	var singlePath string
	for {
		part, err := reader.NextPart()
		if err != nil {
			break
		}
		field := part.FormName()
		switch field {
		case "path", "path[]":
			buf := &bytes.Buffer{}
			_, _ = buf.ReadFrom(io.LimitReader(part, 4096))
			v := strings.TrimSpace(buf.String())
			paths = append(paths, v)

			if singlePath == "" {
				singlePath = v
			}
		case "file", "file[]":
			buf := &bytes.Buffer{}
			_, _ = buf.ReadFrom(io.LimitReader(part, maxFileBytes+1))
			content := append([]byte(nil), buf.Bytes()...)
			if len(content) > maxFileBytes {
				content = nil
				files = append(files, struct {
					name string
					path string
					data []byte
				}{name: part.FileName()})
				_ = part.Close()
				continue
			}
			files = append(files, struct {
				name string
				path string
				data []byte
			}{name: part.FileName(), data: content})
		}
		_ = part.Close()
	}

	okList := make([]deployed, 0, len(files))
	errList := make([]deployed, 0)
	for i, f := range files {
		relRaw := singlePath
		if len(paths) > 1 && i < len(paths) {
			relRaw = paths[i]
		}
		if relRaw == "" {
			relRaw = f.name
		}
		rel, code, msg := normalizePath(relRaw)
		if code != 0 {
			respondErr(w, code, code, msg)
			return
		}
		if f.data == nil {
			errList = append(errList, deployed{Path: rel, Error: "超过单文件 10MB 上限"})
			continue
		}
		res := u.writeDeployed(rel, f.data)
		if res.OK {
			okList = append(okList, res)
		} else {
			errList = append(errList, res)
		}
	}
	respond(w, http.StatusOK, map[string]any{"code": 0, "deployed": okList, "errors": errList})
}

var safeNameRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._\-/]*$`)

// serveFile exposes the upload root read-only (PHP served deployed files from
// the docroot, so mounted paths stay reachable).
func (u *uploader) serveFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	rel := strings.TrimPrefix(r.URL.Path, "/uploads/")
	rel = path.Clean("/" + rel)
	if rel == "/" || !safeNameRe.MatchString(strings.TrimPrefix(rel, "/")) {
		http.NotFound(w, r)
		return
	}
	full := filepath.Join(u.root, filepath.FromSlash(strings.TrimPrefix(rel, "/")))
	root := filepath.Clean(u.root)
	if !strings.HasPrefix(filepath.Clean(full), root+string(os.PathSeparator)) {
		http.NotFound(w, r)
		return
	}
	info, err := os.Stat(full)
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, full)
}
