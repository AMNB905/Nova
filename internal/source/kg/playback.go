package kg

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type hashCandidate struct {
	Hash              string
	Quality           Quality
	APIQuality        string
	PrivilegedQuality string
}

func exactSongHash(song *Song, keys ...string) string {
	if song == nil {
		return ""
	}
	for _, k := range keys {
		v := strings.ToLower(strings.TrimSpace(song.PlatformData[k]))
		if len(v) == 32 {
			return v
		}
	}
	return ""
}

var kugouViperQualities = map[Quality]bool{
	QualityJYMaster: true,
	QualityVivid:    true,
	QualitySky:      true,
}

// kugouPlaybackCandidates mirrors kugouPlaybackCandidates(song, fallback, requested).
func kugouPlaybackCandidates(song *Song, fallback string, requested Quality) []hashCandidate {
	resHash := exactSongHash(song, "res_hash", "ResFileHash", "hash_high", "hash_hires")
	sqHash := exactSongHash(song, "sq_hash", "SQFileHash", "hash_flac", "sqhash")
	hqHash := exactSongHash(song, "hq_hash", "HQFileHash", "hash_320", "320hash")
	fileHash := exactSongHash(song, "file_hash", "FileHash", "hash_128", "hash")

	higherHashes := map[string]bool{}
	for _, h := range []string{resHash, sqHash, hqHash} {
		if len(strings.TrimSpace(h)) == 32 {
			higherHashes[strings.ToLower(strings.TrimSpace(h))] = true
		}
	}
	legacyFallback := strings.ToLower(strings.TrimSpace(fallback))
	if len(legacyFallback) != 32 || higherHashes[legacyFallback] {
		legacyFallback = ""
	}
	viperHash := firstNonEmpty(resHash, sqHash, hqHash, fileHash, legacyFallback)

	type triple struct {
		rawHash, apiQuality, privilegedQuality string
	}
	fields := map[Quality][]triple{
		QualityJYMaster: {{viperHash, "viper_tape", "viper_tape"}},
		QualityVivid:    {{viperHash, "viper_clear", "viper_clear"}},
		QualitySky:      {{viperHash, "viper_atmos", "viper_atmos"}},
		QualityHiRes:    {{resHash, "high", "high"}, {resHash, "hires", "hires"}},
		QualityLossless: {{sqHash, "flac", "flac"}},
		QualityHigh:     {{hqHash, "320", "320"}},
		QualityStandard: {{firstNonEmpty(fileHash, legacyFallback), "128", "128"}},
	}

	type seenKey struct{ hash, api, priv string }
	seen := map[seenKey]bool{}
	var planned []hashCandidate
	for _, q := range kugouFallbackChain(requested) {
		for _, t := range fields[q] {
			h := strings.ToLower(strings.TrimSpace(t.rawHash))
			if len(h) != 32 {
				continue
			}
			key := seenKey{h, t.apiQuality, t.privilegedQuality}
			if seen[key] {
				continue
			}
			seen[key] = true
			planned = append(planned, hashCandidate{Hash: h, Quality: q, APIQuality: t.apiQuality, PrivilegedQuality: t.privilegedQuality})
		}
	}
	if len(planned) > 0 {
		return planned
	}
	safeFallback := strings.ToLower(strings.TrimSpace(fallback))
	if len(safeFallback) != 32 {
		safeFallback = viperHash
	}
	if len(safeFallback) == 32 {
		return []hashCandidate{{Hash: safeFallback, Quality: QualityStandard, APIQuality: "128", PrivilegedQuality: "128"}}
	}
	return nil
}

func upgradeHTTPS(value string) string {
	if strings.HasPrefix(value, "http://") {
		return "https://" + strings.TrimPrefix(value, "http://")
	}
	return value
}

func resolveArtworkFromRoot(root map[string]any) string {
	found := findTextIn(root, "img", "image", "album_img", "cover")
	if found == "" {
		return ""
	}
	return upgradeHTTPS(strings.ReplaceAll(found, "{size}", "500"))
}

func makeResolvedTrack(endpoint string, song *Song, cand hashCandidate, requested Quality, playbackURL string, root map[string]any) *Track {
	artwork := resolveArtworkFromRoot(root)
	if artwork == "" {
		artwork = song.ArtworkURL
	}
	isTrial := detectKugouTrialResponse(root, song.DurationMs)
	bitrate := kugouReportedBitrate(root)
	resolvedQuality := inferKugouReportedQuality(root, bitrate, cand)
	if bitrate <= 0 {
		bitrate = resolvedQuality.nominalBitrate()
	}
	track := &Track{
		URL:                  playbackURL,
		Song:                 *song,
		ArtworkURL:           artwork,
		DurationMs:           song.DurationMs,
		IsTrial:              isTrial,
		RequestedQuality:     string(requested),
		ResolvedQuality:      string(resolvedQuality),
		ResolvedQualityLabel: qualityShortLabel(resolvedQuality),
		Bitrate:              bitrate,
		Endpoint:             endpoint,
	}
	if isTrial {
		track.Message = "酷狗音乐当前提供试听片段"
	}
	return track
}

// resolveKugou mirrors ExperimentalMusicProviders.resolveKugou. cookie may be
// empty (anonymous legacy probe only).
func (s *service) resolveKugou(ctx context.Context, song Song, requested Quality, cookie string, strict bool) (*Track, error) {
	ctx, cancel := context.WithTimeout(ctx, 18*time.Second)
	defer cancel()

	// Account playlist metadata may be cached for days; always enrich with
	// fresh hashes before planning candidates (best-effort).
	resolvedSong := song
	if enriched, err := s.enrichKugouPlaybackSong(ctx, song, cookie); err == nil {
		resolvedSong = enriched
	}
	hash := strings.TrimSpace(resolvedSong.RemoteID)
	if hash == "" {
		return nil, errors.New("酷狗音乐缺少歌曲标识")
	}
	cachedUnplayableReason := resolvedSong.PlatformData["unplayable_reason"]

	result, err := s.resolveKugouAttempt(ctx, &resolvedSong, hash, requested, cookie, strict, cachedUnplayableReason)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, errors.New("酷狗音乐响应超时，请稍后重试")
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, errors.New("酷狗音乐响应超时，请稍后重试")
		}
		return nil, err
	}
	return result, nil
}

func (s *service) resolveKugouAttempt(ctx context.Context, song *Song, hash string, requested Quality, cookie string, strict bool, cachedUnplayableReason string) (*Track, error) {
	allCandidates := kugouPlaybackCandidates(song, hash, requested)
	normalizedRequested := normalizeQualityForKugou(requested)
	var candidates []hashCandidate
	if strict {
		for _, c := range allCandidates {
			if c.Quality == normalizedRequested {
				candidates = append(candidates, c)
			}
		}
	} else {
		candidates = allCandidates
	}

	var trialFallback *Track
	acceptOrDeferTrial := func(t *Track) *Track {
		if t == nil || t.URL == "" {
			return nil
		}
		if !t.IsTrial {
			return t
		}
		if trialFallback == nil {
			trialFallback = t
		}
		return nil
	}

	if cookie != "" {
		for i, cand := range candidates {
			if ctx.Err() != nil {
				break
			}
			if t, _ := s.resolveKugouAuthenticated(ctx, song, cand, cookie, requested, i); t != nil {
				if accepted := acceptOrDeferTrial(t); accepted != nil {
					return accepted, nil
				}
			}
			if t, _ := s.resolveKugouH5(ctx, song, cand, cookie, requested, i); t != nil {
				if accepted := acceptOrDeferTrial(t); accepted != nil {
					return accepted, nil
				}
			}
			if t, _ := s.resolveKugouPrivileged(ctx, song, cand, cookie, requested, i); t != nil {
				if accepted := acceptOrDeferTrial(t); accepted != nil {
					return accepted, nil
				}
			}
		}
	}

	reason := ""
	for i, cand := range candidates {
		if kugouViperQualities[cand.Quality] {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		legacyURL := "https://m.kugou.com/app/i/getSongInfo.php?cmd=playInfo&hash=" + url.QueryEscape(cand.Hash)
		headers := map[string]string{
			"User-Agent": kugouWebUA,
			"Referer":    "https://www.kugou.com/",
		}
		if c := kugouRequestCookie(cookie); c != "" {
			headers["Cookie"] = c
		}
		root, err := s.kugouPublicRaw(ctx, legacyURL, headers)
		if err != nil || root == nil {
			continue
		}
		playbackURL := jText(root, "url")
		if playbackURL != "" {
			artwork := ""
			if raw := jText(root, "album_img"); raw != "" {
				artwork = upgradeHTTPS(strings.ReplaceAll(raw, "{size}", "500"))
			}
			if artwork == "" {
				artwork = song.ArtworkURL
			}
			isTrial := detectKugouTrialResponse(root, song.DurationMs)
			bitrate := kugouReportedBitrate(root)
			resolvedQuality := inferKugouReportedQuality(root, bitrate, cand)
			if bitrate <= 0 {
				bitrate = resolvedQuality.nominalBitrate()
			}
			duration := song.DurationMs
			if !(isTrial && song.DurationMs > 0) {
				if sec, ok := jLong(root, "timeLength"); ok && sec > 0 {
					duration = sec * 1000
				}
			}
			track := &Track{
				URL:                  playbackURL,
				Song:                 *song,
				ArtworkURL:           artwork,
				DurationMs:           duration,
				IsTrial:              isTrial,
				RequestedQuality:     string(requested),
				ResolvedQuality:      string(resolvedQuality),
				ResolvedQualityLabel: qualityShortLabel(resolvedQuality),
				Bitrate:              bitrate,
				Endpoint:             "legacy",
			}
			if isTrial {
				track.Message = "酷狗音乐当前提供试听片段"
			}
			_ = i
			if accepted := acceptOrDeferTrial(track); accepted != nil {
				return accepted, nil
			}
		}
		if e := jFirstText(root, "error"); e != "" {
			reason = e
		}
	}
	if trialFallback != nil && !strict {
		return trialFallback, nil
	}
	message := ""
	switch {
	case reason != "":
		message = "酷狗音乐：" + reason
	case cachedUnplayableReason != "":
		message = cachedUnplayableReason
	case cookie == "":
		message = "请先登录酷狗音乐后播放"
	default:
		message = "当前酷狗账号没有这首歌的播放权益"
	}
	return nil, errors.New(message)
}

// kugouPublicRaw is a best-effort GET returning nil on any failure (mirrors runCatching { getJson() }.getOrNull()).
func (s *service) kugouPublicRaw(ctx context.Context, rawURL string, headers map[string]string) (map[string]any, error) {
	status, _, raw, err := s.doHTTP(ctx, http.MethodGet, rawURL, headers, nil)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("HTTP %d", status)
	}
	root, ok := decodeJSONObject(accountJSONText(raw))
	if !ok {
		return nil, errors.New("酷狗返回格式无效")
	}
	return root, nil
}

func (s *service) resolveKugouAuthenticated(ctx context.Context, song *Song, cand hashCandidate, cookie string, requested Quality, fallbackIndex int) (*Track, error) {
	auth, err := kugouAuth(cookie)
	if err != nil {
		return nil, nil
	}
	edition := auth.Edition
	if auth.Token == "" || auth.UserID == "" || auth.Mid == "" {
		return nil, nil
	}
	now := strconv.FormatInt(time.Now().Unix(), 10)
	playbackVersion := "11430"
	protocolVersion := playbackVersion
	if edition.StoredValue == Concept.StoredValue {
		playbackVersion = "11440"
		protocolVersion = "11436"
	}
	albumID := firstNonEmpty(song.PlatformData["album_id"], "0")
	albumAudioID := firstNonEmpty(song.PlatformData["album_audio_id"], "0")
	params := map[string]string{
		"dfid":           auth.Dfid,
		"mid":            auth.Mid,
		"uuid":           "-",
		"appid":          edition.AppID,
		"clientver":      playbackVersion,
		"clienttime":     now,
		"token":          auth.Token,
		"userid":         auth.UserID,
		"album_id":       albumID,
		"area_code":      "1",
		"hash":           cand.Hash,
		"ssa_flag":       "is_fromtrack",
		"version":        protocolVersion,
		"page_id":        edition.PlaybackPage,
		"quality":        cand.APIQuality,
		"album_audio_id": albumAudioID,
		"behavior":       "play",
		"pid":            edition.PlaybackPid,
		"cmd":            "26",
		"pidversion":     "3001",
		"IsFreePart":     "0",
		"ppage_id":       edition.PlaybackParentPages,
		"cdnBackup":      "1",
		"kcard":          "0",
		"module":         "",
	}
	params["key"] = md5HexText(cand.Hash + edition.PlaybackKeySalt + edition.AppID + auth.Mid + auth.UserID)
	params["signature"] = kugouAndroidSignature(params, "", edition.AndroidSalt)
	rawURL := buildURL("https://gateway.kugou.com/v5/url", params)
	headers := androidHeaders(cookie, auth.Mid, auth.Dfid, now, "trackercdn.kugou.com")
	root, err := s.kugouCallJSON(ctx, http.MethodGet, rawURL, headers, nil, "酷狗音乐播放地址获取失败")
	if err != nil {
		return nil, err
	}
	playbackURL := extractKugouPlaybackURL(root)
	if playbackURL == "" {
		return nil, nil
	}
	return makeResolvedTrack("lite_v5", song, cand, requested, playbackURL, root), nil
}

func (s *service) resolveKugouH5(ctx context.Context, song *Song, cand hashCandidate, cookie string, requested Quality, fallbackIndex int) (*Track, error) {
	auth, err := kugouAuth(cookie)
	if err != nil {
		return nil, nil
	}
	if auth.Token == "" || auth.UserID == "" || auth.Mid == "" {
		return nil, nil
	}
	now := strconv.FormatInt(time.Now().UnixMilli(), 10)
	albumID := firstNonEmpty(song.PlatformData["album_id"], "0")
	albumAudioID := firstNonEmpty(song.PlatformData["album_audio_id"], "0")
	params := map[string]string{
		"srcappid":       kugouH5SrcAppID,
		"clientver":      kugouH5ClientVer,
		"clienttime":     now,
		"mid":            auth.Mid,
		"uuid":           now,
		"dfid":           auth.Dfid,
		"appid":          kugouWebAppID,
		"token":          auth.Token,
		"userid":         auth.UserID,
		"album_id":       albumID,
		"area_code":      "1",
		"hash":           cand.Hash,
		"ssa_flag":       "is_fromtrack",
		"version":        "11430",
		"quality":        cand.APIQuality,
		"album_audio_id": albumAudioID,
		"behavior":       "play",
		"pid":            "2",
		"cmd":            "26",
		"pidversion":     "3001",
		"IsFreePart":     "0",
		"cdnBackup":      "1",
		"module":         "",
	}
	params["key"] = md5HexText(cand.Hash + kugouSignKeySalt + kugouWebAppID + auth.Mid + auth.UserID)
	params["signature"] = kugouWebSignature(params)
	rawURL := buildURL("https://gateway.kugou.com/v5/url", params)
	headers := map[string]string{
		"Referer":    "https://www.kugou.com/",
		"User-Agent": kugouH5UA,
		"x-router":   "trackercdn.kugou.com",
	}
	if c := kugouRequestCookie(cookie); c != "" {
		headers["Cookie"] = c
	}
	root, err := s.kugouCallJSON(ctx, http.MethodGet, rawURL, headers, nil, "酷狗音乐播放地址获取失败")
	if err != nil {
		return nil, err
	}
	playbackURL := extractKugouPlaybackURL(root)
	if playbackURL == "" {
		return nil, nil
	}
	return makeResolvedTrack("h5_v5", song, cand, requested, playbackURL, root), nil
}

func (s *service) resolveKugouPrivileged(ctx context.Context, song *Song, cand hashCandidate, cookie string, requested Quality, fallbackIndex int) (*Track, error) {
	values := cookieMap(cookie)
	auth, err := kugouAuth(cookie)
	if err != nil {
		return nil, nil
	}
	edition := auth.Edition
	if auth.Token == "" || auth.UserID == "" || auth.Mid == "" {
		return nil, nil
	}
	nowMs := time.Now().UnixMilli()
	now := strconv.FormatInt(nowMs/1000, 10)
	albumAudioID := firstNonEmpty(song.PlatformData["album_audio_id"], song.PlatformData["audio_id"], "0")
	cookieVip := firstNonEmpty(values["vip_type"], values["vipType"])
	vipType := "0"
	if cookieVip != "" {
		vipType = cookieVip
	}
	trackerKey := md5HexText(cand.Hash + edition.PlaybackKeySalt + edition.AppID + auth.Mid + auth.UserID)
	vipToken := firstNonEmpty(values["vip_token"], values["viptoken"])
	body := map[string]any{
		"area_code": "1",
		"behavior":  "play",
		"qualities": []string{cand.PrivilegedQuality},
		"resource": map[string]any{
			"album_audio_id":  albumAudioID,
			"collect_list_id": "3",
			"collect_time":    nowMs,
			"hash":            cand.Hash,
			"id":              0,
			"page_id":         1,
			"type":            "audio",
		},
		"token": auth.Token,
		"tracker_param": map[string]any{
			"all_m":         1,
			"auth":          "",
			"is_free_part":  0,
			"key":           trackerKey,
			"module_id":     0,
			"need_climax":   1,
			"need_xcdn":     1,
			"open_time":     "",
			"pid":           edition.PlaybackPid,
			"pidversion":    "3001",
			"priv_vip_type": vipType,
			"viptoken":      vipToken,
		},
		"userid": auth.UserID,
		"vip":    vipType,
	}
	bodyBytes, err := marshalJSONNoEscape(body)
	if err != nil {
		return nil, err
	}
	params := map[string]string{
		"dfid":       auth.Dfid,
		"mid":        auth.Mid,
		"uuid":       "-",
		"appid":      edition.AppID,
		"clientver":  edition.ClientVersion,
		"clienttime": now,
		"token":      auth.Token,
		"userid":     auth.UserID,
	}
	params["signature"] = kugouAndroidSignature(params, string(bodyBytes), edition.AndroidSalt)
	rawURL := buildURL("https://tracker.kugou.com/v6/priv_url", params)
	headers := androidHeaders(cookie, auth.Mid, auth.Dfid, now, "")
	headers["Content-Type"] = "application/json; charset=utf-8"
	root, err := s.kugouCallJSON(ctx, http.MethodPost, rawURL, headers, bodyBytes, "酷狗音乐播放地址获取失败")
	if err != nil {
		return nil, err
	}
	status, hasStatus := jLong(root, "status")
	if !hasStatus {
		status = 1
	}
	code, hasCode := jLong(root, "error_code")
	if !hasCode {
		code, hasCode = jLong(root, "errcode")
	}
	if !hasCode {
		code = 0
	}
	statusOk := status == 1 && code == 0
	playbackURL := ""
	if statusOk {
		playbackURL = extractKugouPlaybackURL(root)
	}
	if playbackURL == "" {
		return nil, nil
	}
	return makeResolvedTrack("priv_v6", song, cand, requested, playbackURL, root), nil
}

func pickURLFromContainer(container map[string]any) string {
	if container == nil {
		return ""
	}
	for _, key := range []string{"url", "play_url", "backupUrl", "play_backup_url", "backup_url"} {
		value, ok := container[key]
		if !ok {
			continue
		}
		var candidate string
		switch t := value.(type) {
		case []any:
			for _, item := range t {
				if s, ok := scalarText(item); ok && s != "" {
					candidate = s
					break
				}
			}
		default:
			candidate, _ = scalarText(t)
		}
		candidate = strings.ReplaceAll(candidate, `\/`, "/")
		if strings.HasPrefix(candidate, "http://") || strings.HasPrefix(candidate, "https://") {
			return candidate
		}
	}
	return ""
}

// extractKugouPlaybackURL mirrors extractKugouPlaybackUrl for v5/url body
// (`data` object or root) and v6/priv_url (`data` array with info/relate_goods).
func extractKugouPlaybackURL(root map[string]any) string {
	if root == nil {
		return ""
	}
	if u := pickURLFromContainer(root); u != "" {
		return u
	}
	switch data := root["data"].(type) {
	case map[string]any:
		if u := pickURLFromContainer(data); u != "" {
			return u
		}
	case []any:
		for _, entry := range data {
			obj, ok := entry.(map[string]any)
			if !ok {
				continue
			}
			if u := pickURLFromContainer(obj); u != "" {
				return u
			}
			if u := pickURLFromContainer(objAt(obj, "info")); u != "" {
				return u
			}
			for _, related := range arrAt(obj, "relate_goods") {
				relObj, ok := related.(map[string]any)
				if !ok {
					continue
				}
				if u := pickURLFromContainer(relObj); u != "" {
					return u
				}
				if u := pickURLFromContainer(objAt(relObj, "info")); u != "" {
					return u
				}
			}
		}
	}
	return ""
}

// detectKugouTrialResponse mirrors detectKugouTrialResponse.
func detectKugouTrialResponse(root map[string]any, fullDurationMs int64) bool {
	if v, ok := findLongIn(root, "is_free_part", "free_part", "isFreePart"); ok && v == 1 {
		return true
	}
	if v, ok := findLongIn(root, "fail_process"); ok && v == 4 {
		return true
	}
	reportedSec, _ := findLongIn(root, "timeLength", "time_length", "timelength")
	if reportedSec >= 15 && reportedSec <= 90 && fullDurationMs >= 100_000 && reportedSec*1000 < fullDurationMs-30_000 {
		return true
	}
	return false
}

// kugouReportedBitrate mirrors kugouReportedBitrate.
func kugouReportedBitrate(root map[string]any) int64 {
	raw, _ := findLongIn(root, "bitrate", "bitRate", "bit_rate", "Bitrate", "BitRate", "br")
	if raw >= 1 && raw <= 9_999 {
		return raw * 1000
	}
	return raw
}

// inferKugouReportedQuality mirrors inferKugouReportedQuality.
func inferKugouReportedQuality(root map[string]any, bitrate int64, candidate hashCandidate) Quality {
	reported := strings.ToLower(strings.TrimSpace(findTextIn(root, "quality", "quality_level", "qualityLevel", "level")))
	ext := strings.ToLower(strings.TrimSpace(findTextIn(root, "extName", "ext_name", "format", "file_type", "ext")))
	var mapped Quality
	ok := true
	switch reported {
	case "viper_tape", "jymaster", "master":
		mapped = QualityJYMaster
	case "viper_clear", "viper_super", "clear":
		mapped = QualityVivid
	case "viper_atmos", "atmos", "panorama":
		mapped = QualitySky
	case "high", "hires", "hi_res", "hi-res", "res":
		mapped = QualityHiRes
	case "flac", "lossless", "sq":
		mapped = QualityLossless
	case "320", "exhigh", "hq":
		mapped = QualityHigh
	case "128", "standard", "normal", "std":
		mapped = QualityStandard
	default:
		ok = false
	}
	if ok {
		return mapped
	}
	if ext == "mp3" && bitrate >= 1 && bitrate <= 192_000 && qualityRank(candidate.Quality) > qualityRank(QualityStandard) {
		return QualityStandard
	}
	if ext == "mp3" && bitrate >= 240_000 && bitrate <= 360_000 && qualityRank(candidate.Quality) > qualityRank(QualityHigh) {
		return QualityHigh
	}
	return candidate.Quality
}

// classifyKugouRelatedQuality mirrors classifyKugouRelatedQuality.
func classifyKugouRelatedQuality(bitrate *int64, level string) (Quality, bool) {
	normalized := strings.ToLower(strings.TrimSpace(level))
	switch {
	case strings.Contains(normalized, "hires") || strings.Contains(normalized, "hi-res") ||
		strings.Contains(normalized, "res") || strings.Contains(normalized, "master"):
		return QualityHiRes, true
	case strings.Contains(normalized, "flac") || strings.Contains(normalized, "lossless") || normalized == "sq":
		return QualityLossless, true
	case strings.Contains(normalized, "320") || normalized == "hq":
		return QualityHigh, true
	case strings.Contains(normalized, "128") || strings.Contains(normalized, "standard") || normalized == "std":
		return QualityStandard, true
	}
	if n, err := strconv.ParseInt(normalized, 10, 64); err == nil && n > 0 {
		switch n {
		case 1, 2:
			return QualityStandard, true
		case 3, 4:
			return QualityHigh, true
		case 5:
			return QualityLossless, true
		default:
			return QualityHiRes, true
		}
	}
	if bitrate == nil || *bitrate <= 0 {
		return "", false
	}
	raw := *bitrate
	kbps := raw
	if raw >= 10_000 {
		kbps = raw / 1000
	}
	switch {
	case kbps <= 160:
		return QualityStandard, true
	case kbps <= 400:
		return QualityHigh, true
	case kbps < 900:
		return QualityLossless, true
	default:
		return QualityHiRes, true
	}
}

func hash32(value string) string {
	v := strings.TrimSpace(value)
	if len(v) == 32 {
		return v
	}
	return ""
}

// kugouResourceData mirrors kugouResourceData: normalize hashes across flat and
// nested audio views, including relate_goods quality metadata.
func kugouResourceData(item map[string]any) map[string]string {
	if item == nil {
		return map[string]string{}
	}
	containers := []map[string]any{item}
	for _, key := range []string{"audio_info", "base", "song_info", "track_info"} {
		if c := objAt(item, key); c != nil {
			containers = append(containers, c)
		}
	}
	pick := func(keys ...string) string {
		for _, c := range containers {
			for _, k := range keys {
				if s, ok := scalarText(c[k]); ok {
					if h := hash32(s); h != "" {
						return h
					}
				}
			}
		}
		return ""
	}
	var goods []map[string]any
	for _, c := range containers {
		for _, g := range arrAt(c, "relate_goods") {
			if obj := asObj(g); obj != nil {
				goods = append(goods, obj)
			}
		}
	}
	relatedHash := func(q Quality) string {
		for _, good := range goods {
			var br *int64
			if n, ok := jFirstLong(good, "bitrate", "bit_rate", "Bitrate", "BitRate"); ok {
				br = &n
			}
			level := jFirstText(good, "level", "quality", "quality_level", "qualityLevel", "format")
			detected, ok := classifyKugouRelatedQuality(br, level)
			if !ok || detected != q {
				continue
			}
			if h := hash32(jFirstText(good, "hash", "Hash", "file_hash", "FileHash")); h != "" {
				return h
			}
		}
		return ""
	}
	standard := firstNonEmpty(pick("FileHash", "filehash", "file_hash", "hash_128", "Hash_128", "hash", "Hash"), relatedHash(QualityStandard))
	hq := firstNonEmpty(pick("HQFileHash", "hqfilehash", "hq_hash", "hash_320", "320hash", "HQHash", "Hash_320"), relatedHash(QualityHigh))
	sq := firstNonEmpty(pick("SQFileHash", "sqfilehash", "sq_hash", "hash_flac", "sqhash", "SQHash", "Hash_flac"), relatedHash(QualityLossless))
	res := firstNonEmpty(pick("ResFileHash", "resfilehash", "res_hash", "hash_high", "hash_hires", "Hash_high"), relatedHash(QualityHiRes))
	var trans map[string]any
	for _, c := range containers {
		if t := objAt(c, "trans_param"); t != nil {
			trans = t
			break
		}
	}
	out := map[string]string{}
	if standard != "" {
		out["hash"] = standard
		out["file_hash"] = standard
	}
	if hq != "" {
		out["hq_hash"] = hq
	}
	if sq != "" {
		out["sq_hash"] = sq
	}
	if res != "" {
		out["res_hash"] = res
	}
	if trans != nil {
		if h := hash32(jText(trans, "ogg_320_hash")); h != "" {
			out["ogg_320_hash"] = h
		}
		if h := hash32(jText(trans, "ogg_128_hash")); h != "" {
			out["ogg_128_hash"] = h
		}
	}
	return out
}

func cloneSong(song Song) Song {
	out := song
	out.PlatformData = make(map[string]string, len(song.PlatformData)+4)
	for k, v := range song.PlatformData {
		out.PlatformData[k] = v
	}
	if song.CatalogArtists != nil {
		out.CatalogArtists = append([]ArtistRef(nil), song.CatalogArtists...)
	}
	if song.CatalogAlbum != nil {
		albumCopy := *song.CatalogAlbum
		out.CatalogAlbum = &albumCopy
	}
	return out
}

// enrichKugouPlaybackSong mirrors enrichKugouPlaybackSong: completes the exact
// 128/320/FLAC/Hi-Res hashes from m.kugou.com song info and KMR audio detail.
func (s *service) enrichKugouPlaybackSong(ctx context.Context, song Song, cookie string) (Song, error) {
	working := cloneSong(song)
	working.ensurePlatform()
	complete := true
	for _, key := range []string{"file_hash", "hq_hash", "sq_hash", "res_hash"} {
		if len(working.PlatformData[key]) != 32 {
			complete = false
			break
		}
	}
	if complete {
		return working, nil
	}
	if working.Source == "" {
		working.Source = "kugou"
	}
	albumAudioID, _ := strconv.ParseInt(strings.TrimSpace(working.PlatformData["album_audio_id"]), 10, 64)
	if albumAudioID <= 0 {
		hash := strings.TrimSpace(working.RemoteID)
		if len(hash) == 32 {
			headers := map[string]string{
				"Referer":    "https://www.kugou.com/",
				"User-Agent": kugouPCUA,
			}
			if c := kugouRequestCookie(cookie); c != "" {
				headers["Cookie"] = c
			}
			infoURL := "https://m.kugou.com/api/v3/song/info?hash=" + url.QueryEscape(hash)
			if root, err := s.kugouPublicRaw(ctx, infoURL, headers); err == nil {
				if infoData := objAt(root, "data"); infoData != nil {
					extra := objAt(infoData, "extra")
					hydrated := map[string]string{}
					if raw := jFirstText(infoData, "album_audio_id", "audio_id", "mixsongid", "MixSongID"); raw != "" {
						if _, err := strconv.ParseInt(raw, 10, 64); err == nil {
							hydrated["album_audio_id"] = raw
						}
					}
					if raw := jFirstText(infoData, "album_id", "AlbumID"); raw != "" {
						hydrated["album_id"] = raw
					}
					if extra != nil {
						if h := hash32(jFirstText(extra, "128hash", "hash")); h != "" {
							hydrated["file_hash"] = h
						}
						if h := hash32(jFirstText(extra, "320hash")); h != "" {
							hydrated["hq_hash"] = h
						}
						if h := hash32(jFirstText(extra, "sqhash")); h != "" {
							hydrated["sq_hash"] = h
						}
						if h := hash32(jFirstText(extra, "highhash", "hash_high")); h != "" {
							hydrated["res_hash"] = h
						}
					}
					if len(hydrated) > 0 {
						for k, v := range hydrated {
							working.PlatformData[k] = v
						}
						albumAudioID, _ = strconv.ParseInt(strings.TrimSpace(working.PlatformData["album_audio_id"]), 10, 64)
					}
				}
			}
		}
	}
	if albumAudioID <= 0 || cookie == "" {
		return working, nil
	}
	body := map[string]any{
		"data":   []map[string]any{{"entity_id": albumAudioID}},
		"fields": "base,audio_info,album_info",
	}
	root, err := s.kugouAndroidPost(ctx, "https://gateway.kugou.com/kmr/v2/audio", "openapi.kugou.com",
		body, cookie, nil, map[string]string{"KG-TID": "238"}, "酷狗音质信息加载失败", true)
	if err != nil {
		return working, nil
	}
	arr := findFirstArrayIn(root, "data", "info", "list")
	if len(arr) == 0 {
		return working, nil
	}
	item, ok := arr[0].(map[string]any)
	if !ok {
		return working, nil
	}
	resources := kugouResourceData(item)
	if len(resources) == 0 {
		return working, nil
	}
	if strings.TrimSpace(working.RemoteID) == "" && resources["hash"] != "" {
		working.RemoteID = resources["hash"]
	}
	for k, v := range resources {
		working.PlatformData[k] = v
	}
	return working, nil
}

// buildSongFromParams builds a Song from the flat query parameters accepted by
// /api/link and /api/lyrics.
func buildSongFromParams(get func(string) string) Song {
	song := Song{
		ID:           strings.TrimSpace(get("id")),
		Title:        strings.TrimSpace(get("title")),
		Artist:       strings.TrimSpace(get("artist")),
		Album:        strings.TrimSpace(get("album")),
		AlbumID:      strings.TrimSpace(get("album_id")),
		DurationMs:   parseInt64Loose(get("durationMs")),
		Source:       "kugou",
		RemoteID:     strings.TrimSpace(firstNonEmpty(get("hash"), get("remoteId"))),
		ArtworkURL:   strings.TrimSpace(get("artworkUrl")),
		PlatformData: map[string]string{},
	}
	if song.DurationMs <= 0 {
		if sec := parseInt64Loose(get("duration")); sec > 0 {
			song.DurationMs = sec * 1000
		}
	}
	for _, key := range []string{"hash", "file_hash", "hq_hash", "sq_hash", "res_hash", "ogg_320_hash", "ogg_128_hash", "album_id", "album_audio_id", "fileid", "fileid_listid", "privilege", "media_privilege", "requires_vip", "unplayable_reason"} {
		if v := strings.TrimSpace(get(key)); v != "" {
			song.PlatformData[key] = v
		}
	}
	if song.RemoteID != "" {
		if _, ok := song.PlatformData["hash"]; !ok {
			song.PlatformData["hash"] = strings.ToLower(song.RemoteID)
		}
		if _, ok := song.PlatformData["file_hash"]; !ok {
			song.PlatformData["file_hash"] = strings.ToLower(song.RemoteID)
		}
	}
	return song
}

func parseInt64Loose(value string) int64 {
	s := strings.TrimSpace(value)
	if s == "" {
		return 0
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
		return int64(f)
	}
	return 0
}

// songFromJSONMap parses a Song from a decoded JSON object (lenient toward
// numeric strings inside platformData).
func songFromJSONMap(m map[string]any) Song {
	get := func(keys ...string) string {
		for _, k := range keys {
			if s, ok := scalarText(m[k]); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
		return ""
	}
	song := Song{
		ID:           get("id"),
		Title:        get("title"),
		Artist:       get("artist"),
		Album:        get("album"),
		AlbumID:      get("albumId", "album_id"),
		DurationMs:   parseInt64Loose(get("durationMs", "duration_ms")),
		Source:       "kugou",
		RemoteID:     get("remoteId", "remote_id", "hash"),
		ArtworkURL:   get("artworkUrl", "artwork_url"),
		PlatformData: map[string]string{},
	}
	if song.DurationMs <= 0 {
		if sec := parseInt64Loose(get("duration")); sec > 0 {
			song.DurationMs = sec * 1000
		}
	}
	for k, v := range asObj(m["platformData"]) {
		if s, ok := scalarText(v); ok {
			song.PlatformData[k] = s
		}
	}
	for _, key := range []string{"hash", "file_hash", "hq_hash", "sq_hash", "res_hash", "album_id", "album_audio_id", "fileid", "fileid_listid", "privilege", "media_privilege", "requires_vip", "unplayable_reason"} {
		if v := get(key); v != "" {
			if _, exists := song.PlatformData[key]; !exists {
				song.PlatformData[key] = v
			}
		}
	}
	return song
}
