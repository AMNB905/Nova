package bd

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

const bodianStreamEndpoint = "play/music/v2/audioUrl"

type streamCandidate struct {
	url         string
	format      string
	bitrateKbps int64
	durationSec int64
	quality     Quality
	isTrial     bool
}

func streamQuality(format string, bitrateKbps int64) Quality {
	if strings.EqualFold(format, "flac") || bitrateKbps >= 2000 {
		return QualityLossless
	}
	if bitrateKbps >= 320 {
		return QualityHigh
	}
	return QualityStandard
}

func bodianTrackIsTrial(data obj, knownDurationMs int64, durationSec int64) bool {
	if b := jBoolPtr(data, "isTrial", "is_trial", "isPreview", "is_preview", "isFreePart"); b != nil && *b {
		return true
	}
	if knownDurationMs >= 90000 && durationSec >= 1 && durationSec <= 75 && durationSec*1000 < knownDurationMs-15000 {
		return true
	}
	return false
}

func normalizeStreamBitrate(raw int64, requestedBps int, format string) int64 {
	br := raw
	if br <= 0 {
		br = int64(requestedBps)
	}
	if br == 20000 && strings.EqualFold(format, "flac") {
		br = 2000
	}
	return br
}

func bitrateToBPS(kbps int64) int64 {
	if kbps > 0 && kbps < 10000 {
		return kbps * 1000
	}
	return kbps
}

// resolveBodianStream mirrors Songguo's playback resolution:
// quality plan -> bitrate fallback -> trial clip detection -> best candidate.
func (s *service) resolveBodianStream(ctx context.Context, c *Credentials, musicID string, requested Quality, exact bool, known *Song) (*Track, error) {
	plan := bodianBitratePlan(requested)
	devID := s.deviceFor(c, "")
	requiredRank := qualityRank(requested)
	knownDurationMs := int64(0)
	if known != nil {
		knownDurationMs = known.DurationMs
	}

	var best, trialBest *streamCandidate
	signedOutErr := false
	var lastErr error
	for _, br := range plan {
		if ctx.Err() != nil {
			break
		}
		data, err := s.winAPI(ctx, http.MethodGet, bodianStreamEndpoint, [][2]string{
			{"devId", devID},
			{"musicId", musicID},
			{"br", strconv.Itoa(br)},
			{"freeSign", ""},
		}, nil, c, devID, nil)
		if err != nil {
			lastErr = err
			if bdIsSignedOut(err) {
				signedOutErr = true
				break
			}
			continue
		}
		format := strings.ToLower(jText(data, "format"))
		switch format {
		case "", "mp3", "flac", "aac", "m4a", "ogg":
		default:
			lastErr = fmt.Errorf("波点返回了不支持的音频格式：%s", format)
			continue
		}
		streamURL := bdSafeStreamURL(jText(data, "audioHttpsUrl", "audio_url_https"))
		if streamURL == "" {
			streamURL = bdSafeStreamURL(jText(data, "audioUrl", "url"))
		}
		if streamURL == "" {
			lastErr = errors.New("波点未返回可用播放地址")
			continue
		}
		bitrateKbps := normalizeStreamBitrate(jIntVal(data, "bitrate", "br"), br, format)
		qual := streamQuality(format, bitrateKbps)
		durationSec := jIntVal(data, "duration", "durationSec")
		cand := &streamCandidate{
			url:         streamURL,
			format:      format,
			bitrateKbps: bitrateKbps,
			durationSec: durationSec,
			quality:     qual,
			isTrial:     bodianTrackIsTrial(data, knownDurationMs, durationSec),
		}
		if cand.isTrial {
			if trialBest == nil || qualityRank(cand.quality) > qualityRank(trialBest.quality) ||
				(qualityRank(cand.quality) == qualityRank(trialBest.quality) && cand.bitrateKbps > trialBest.bitrateKbps) {
				trialBest = cand
			}
			continue
		}
		if exact && qual != requested {
			continue
		}
		if best == nil || qualityRank(cand.quality) > qualityRank(best.quality) ||
			(qualityRank(cand.quality) == qualityRank(best.quality) && cand.bitrateKbps > best.bitrateKbps) {
			best = cand
		}
		if qualityRank(qual) >= requiredRank {
			break
		}
	}

	chosen := best
	usingTrial := false
	if chosen == nil && trialBest != nil && !exact {
		chosen = trialBest
		usingTrial = true
	}
	if chosen == nil {
		if exact {
			return nil, fmt.Errorf("波点音乐当前暂未提供 %s 音质，请切换其他音质", qualityLabel(requested))
		}
		if signedOutErr && lastErr != nil {
			return nil, lastErr
		}
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, errors.New("波点音乐暂无法播放这首歌曲")
	}

	durationMs := knownDurationMs
	if durationMs <= 0 && chosen.durationSec > 0 {
		durationMs = chosen.durationSec * 1000
	}
	if durationMs <= 0 && known != nil && known.DurationMs > 0 {
		durationMs = known.DurationMs
	}

	song := Song{ID: musicID, Title: "波点歌曲", Artist: "未知歌手", Source: bdSourceName, RemoteID: musicID}
	if known != nil {
		song = *known
	}
	if song.ID == "" {
		song.ID = musicID
	}
	if song.RemoteID == "" {
		song.RemoteID = musicID
	}
	if song.Source == "" {
		song.Source = bdSourceName
	}
	if song.DurationMs <= 0 {
		song.DurationMs = durationMs
	}
	if song.PlatformData == nil {
		song.PlatformData = map[string]string{}
	}
	if song.PlatformData["bodian_id"] == "" {
		song.PlatformData["bodian_id"] = musicID
	}
	song.PlatformData["playback_requested_quality"] = string(requested)
	song.PlatformData["playback_resolved_quality"] = string(chosen.quality)
	if chosen.quality == requested {
		delete(song.PlatformData, "playback_quality_cap")
	} else {
		song.PlatformData["playback_quality_cap"] = string(chosen.quality)
	}
	bitrateBPS := bitrateToBPS(chosen.bitrateKbps)
	song.PlatformData["playback_quality_label"] = qualityLabel(chosen.quality)
	song.PlatformData["playback_quality_bitrate"] = strconv.FormatInt(bitrateBPS, 10)

	track := &Track{
		OK:                   true,
		URL:                  chosen.url,
		Song:                 song,
		ArtworkURL:           song.ArtworkURL,
		DurationMs:           durationMs,
		IsTrial:              usingTrial,
		RequestedQuality:     string(requested),
		ResolvedQuality:      string(chosen.quality),
		ResolvedQualityLabel: qualityLabel(chosen.quality),
		Bitrate:              bitrateBPS,
		Format:               chosen.format,
		Endpoint:             bodianStreamEndpoint,
	}
	if usingTrial {
		track.Message = "当前账号仅支持试听片段"
	}
	return track, nil
}
