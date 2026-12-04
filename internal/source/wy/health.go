package wy

import (
	"bytes"
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"ammusic/internal/upstream"
)

// probeAudioSeconds ports index.php::probeAudioSeconds: HEAD for the total
// size, then a 1 MiB range read parsed as m4a (mvhd) or mp3 (Xing/CBR).
func probeAudioSeconds(ctx context.Context, cl *upstream.Client, target string) (float64, bool) {
	var total int64
	if resp, err := cl.Do(ctx, upstream.Request{
		Method:  http.MethodHead,
		URL:     target,
		Timeout: 10 * time.Second,
	}); err == nil && resp.Status > 0 {
		if n, err := strconv.ParseInt(strings.TrimSpace(resp.Header.Get("Content-Length")), 10, 64); err == nil {
			total = n
		}
	}

	resp, err := cl.Do(ctx, upstream.Request{
		Method:  http.MethodGet,
		URL:     target,
		Headers: map[string]string{"Range": "bytes=0-1048575"},
		Timeout: 15 * time.Second,
	})
	if err != nil {
		return 0, false
	}
	data := resp.Body
	if len(data) == 0 {
		return 0, false
	}

	// m4a: mvhd box -> duration / timescale
	if idx := bytes.Index(data, []byte("mvhd")); idx >= 0 {
		ver := byteAt(data, idx+4)
		var ts, dur int64
		if ver == 0 {
			ts = u32be(data, idx+16)
			dur = u32be(data, idx+20)
		} else {
			ts = u32be(data, idx+24)
			dur = u64be(data, idx+28)
		}
		if ts > 0 {
			return float64(dur) / float64(ts), true
		}
	}
	return parseMP3Seconds(data, total)
}

func byteAt(d []byte, off int) byte {
	if off < 0 || off >= len(d) {
		return 0
	}
	return d[off]
}

func u32be(d []byte, off int) int64 {
	var v int64
	for i := 0; i < 4; i++ {
		v = (v << 8) | int64(byteAt(d, off+i))
	}
	return v
}

func u64be(d []byte, off int) int64 {
	var v int64
	for i := 0; i < 8; i++ {
		v = (v << 8) | int64(byteAt(d, off+i))
	}
	return v
}

var (
	mp3Bitrates = [16]int{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 0}
	mp3SRates   = [4]int{44100, 48000, 32000, 0}
)

// parseMP3Seconds ports wy_parse_mp3_seconds.
func parseMP3Seconds(data []byte, totalBytes int64) (float64, bool) {
	length := len(data)
	pos := 0
	if length > 10 && string(data[:3]) == "ID3" {
		pos = 10 + ((int(data[6]&0x7F) << 21) | (int(data[7]&0x7F) << 14) |
			(int(data[8]&0x7F) << 7) | int(data[9]&0x7F))
	}
	limit := length - 4
	if pos+4096 < limit {
		limit = pos + 4096
	}
	for p := pos; p <= limit; p++ {
		b1 := data[p]
		b2 := data[p+1]
		b3 := data[p+2]
		b4 := data[p+3]
		if b1 != 0xFF || (b2&0xE0) != 0xE0 {
			continue
		}
		verBits := int((b2 >> 3) & 3)   // 3=MPEG1, 2=MPEG2, 0=MPEG2.5
		layerBits := int((b2 >> 1) & 3) // 1=Layer3
		brIdx := int((b3 >> 4) & 0xF)
		srIdx := int((b3 >> 2) & 3)
		if layerBits != 1 || brIdx == 0 || brIdx == 15 || srIdx == 3 {
			continue
		}
		bitrate := mp3Bitrates[brIdx]
		if verBits != 3 {
			bitrate *= 2
		}
		sampleRate := mp3SRates[srIdx]
		if verBits == 2 {
			sampleRate /= 2
		} else if verBits == 0 {
			sampleRate /= 4
		}
		if bitrate <= 0 || sampleRate <= 0 {
			continue
		}
		samplesPerFrame := 1152
		if verBits != 3 {
			samplesPerFrame = 576
		}
		mono := ((b4 >> 6) & 3) == 3
		var xingOff int
		if verBits == 3 {
			if mono {
				xingOff = 21
			} else {
				xingOff = 36
			}
		} else if mono {
			xingOff = 17
		} else {
			xingOff = 24
		}
		if p+xingOff+12 <= length {
			tag := string(data[p+xingOff : p+xingOff+4])
			if tag == "Xing" || tag == "Info" {
				flags := u32be(data, p+xingOff+4)
				if flags&1 != 0 {
					frames := u32be(data, p+xingOff+8)
					if frames > 0 {
						return float64(frames*int64(samplesPerFrame)) / float64(sampleRate), true
					}
				}
			}
		}
		if totalBytes > int64(pos) {
			return float64((totalBytes-int64(pos))*8) / float64(int64(bitrate)*1000), true
		}
		return 0, false
	}
	return 0, false
}
