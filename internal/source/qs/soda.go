package qs

// Port of qs/soda_crypto.php (itself ported from guohuiyuan/music-lib
// soda/crypto.go and qishui-signer/soda-crypto.mjs). Do not "improve" the
// algorithms: the spade key derivation and the sample layout are wire exact.

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
)

const qcAESBlock = 16

func qcBitCount(n int) int {
	u := uint32(n)
	u = u - ((u >> 1) & 0x55555555)
	u = (u & 0x33333333) + ((u >> 2) & 0x33333333)
	return int((((u + (u >> 4)) & 0x0F0F0F0F) * 0x01010101) >> 24)
}

// qcDecodeBase36 mirrors qc_decode_base36: returns 0xFF for non [0-9a-z].
func qcDecodeBase36(b byte) int {
	if b >= '0' && b <= '9' {
		return int(b - '0')
	}
	if b >= 'a' && b <= 'z' {
		return int(b-'a') + 10
	}
	return 0xFF
}

func qcDecryptSpadeInner(keyBytes []byte) []byte {
	buff := make([]byte, 0, len(keyBytes)+2)
	buff = append(buff, 0xFA, 0x55)
	buff = append(buff, keyBytes...)
	out := make([]byte, len(keyBytes))
	for i := 0; i < len(keyBytes); i++ {
		v := (int(keyBytes[i]) ^ int(buff[i])) - qcBitCount(i) - 21
		for v < 0 {
			v += 255
		}
		out[i] = byte(v & 0xFF)
	}
	return out
}

// base64Strict mirrors PHP base64_decode($s, true): whitespace is ignored and
// missing padding is tolerated, anything else invalid fails.
func base64Strict(s string) ([]byte, bool) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '\r', '\n':
			continue
		default:
			b.WriteByte(s[i])
		}
	}
	clean := b.String()
	if rem := len(clean) % 4; rem != 0 {
		clean += strings.Repeat("=", 4-rem)
	}
	out, err := base64.StdEncoding.DecodeString(clean)
	if err != nil {
		return nil, false
	}
	return out, true
}

// qcExtractKey mirrors qc_extract_key: spade_a/play_auth → 32 hex chars.
func qcExtractKey(playAuth string) (string, error) {
	data, ok := base64Strict(playAuth)
	if !ok || len(data) < 3 {
		return "", errors.New("auth data too short or invalid base64")
	}
	n := len(data)
	paddingLen := int(data[0]^data[1]^data[2]) - 48
	if paddingLen < 0 || n < paddingLen+2 {
		return "", errors.New("invalid padding length")
	}
	inner := data[1 : n-paddingLen]
	tmp := qcDecryptSpadeInner(inner)
	if len(tmp) == 0 {
		return "", errors.New("spade inner decryption failed")
	}
	skip := qcDecodeBase36(tmp[0])
	endIndex := 1 + (n - paddingLen - 2) - skip
	if endIndex > len(tmp) || endIndex < 1 {
		return "", errors.New("spade index out of bounds")
	}
	return string(tmp[1:endIndex]), nil
}

// qcKeyBytesFromPlayAuth hex decodes the extracted key (must be 16 bytes).
func qcKeyBytesFromPlayAuth(playAuth string) ([]byte, error) {
	hexKey, err := qcExtractKey(playAuth)
	if err != nil {
		return nil, err
	}
	key, err := decodeHexExact(hexKey)
	if err != nil || len(key) != 16 {
		return nil, errors.New("invalid aes key length")
	}
	return key, nil
}

func decodeHexExact(s string) ([]byte, error) {
	if len(s)%2 != 0 {
		return nil, errors.New("odd hex length")
	}
	out := make([]byte, len(s)/2)
	for i := 0; i < len(out); i++ {
		hi, ok1 := hexNibble(s[2*i])
		lo, ok2 := hexNibble(s[2*i+1])
		if !ok1 || !ok2 {
			return nil, errors.New("invalid hex")
		}
		out[i] = hi<<4 | lo
	}
	return out, nil
}

func hexNibble(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// ---------------- MP4 box parsing ----------------

type qcBox struct {
	offset int
	size   int
	header int
	data   []byte
}

func qcFindBox(data []byte, boxType string, start, end int) *qcBox {
	if end > len(data) {
		end = len(data)
	}
	pos := start
	for pos+8 <= end {
		size := int(binary.BigEndian.Uint32(data[pos : pos+4]))
		if size < 8 {
			break
		}
		if string(data[pos+4:pos+8]) == boxType {
			boxEnd := pos + size
			if boxEnd > len(data) {
				boxEnd = len(data)
			}
			return &qcBox{offset: pos, size: size, header: 8, data: data[pos+8 : boxEnd]}
		}
		pos += size
	}
	return nil
}

func qcBoxChildStart(boxType string, offset, headerSize int) (int, bool) {
	switch boxType {
	case "moov", "trak", "mdia", "minf", "stbl", "sinf", "schi":
		return offset + headerSize, true
	case "stsd":
		return offset + headerSize + 8, true
	case "enca", "mp4a", "alac", "fLaC":
		return offset + headerSize + 28, true
	}
	return 0, false
}

func qcFindBoxDeep(data []byte, boxType string, start, end int) *qcBox {
	if end > len(data) {
		end = len(data)
	}
	pos := start
	for pos+8 <= end {
		size64 := int64(binary.BigEndian.Uint32(data[pos : pos+4]))
		headerSize := 8
		if size64 == 1 {
			if pos+16 > end {
				break
			}
			size64 = int64(binary.BigEndian.Uint64(data[pos+8 : pos+16]))
			headerSize = 16
		}
		if size64 < int64(headerSize) || int64(pos)+size64 > int64(end) {
			break
		}
		size := int(size64)
		currentType := string(data[pos+4 : pos+8])
		if currentType == boxType {
			payloadEnd := pos + size
			if payloadEnd > len(data) {
				payloadEnd = len(data)
			}
			return &qcBox{offset: pos, size: size, header: headerSize, data: data[pos+headerSize : payloadEnd]}
		}
		if childStart, ok := qcBoxChildStart(currentType, pos, headerSize); ok && childStart < pos+size {
			if found := qcFindBoxDeep(data, boxType, childStart, pos+size); found != nil {
				return found
			}
		}
		pos += size
	}
	return nil
}

func qcParseStsz(data []byte) []int {
	if len(data) < 12 {
		return nil
	}
	fixed := int(binary.BigEndian.Uint32(data[4:8]))
	count := int(binary.BigEndian.Uint32(data[8:12]))
	if count < 0 || count > len(data) {
		// Defensive: a corrupt count must not allocate gigabytes.
		if fixed == 0 {
			count = (len(data) - 12) / 4
		}
	}
	sizes := make([]int, 0, count)
	if fixed != 0 {
		for i := 0; i < count; i++ {
			sizes = append(sizes, fixed)
		}
		return sizes
	}
	for i := 0; i < count; i++ {
		at := 12 + i*4
		if at+4 <= len(data) {
			sizes = append(sizes, int(binary.BigEndian.Uint32(data[at:at+4])))
		}
	}
	return sizes
}

func qcDefaultPerSampleIVSize(data []byte, start, end int) int {
	tenc := qcFindBoxDeep(data, "tenc", start, end)
	if tenc != nil && len(tenc.data) >= 8 {
		ivSize := int(tenc.data[7])
		if ivSize == 8 || ivSize == 16 {
			return ivSize
		}
	}
	return 8
}

func qcEncryptedSampleOriginalFormat(stsdData []byte) string {
	idx := bytes.Index(stsdData, []byte("frma"))
	if idx < 4 || idx+8 > len(stsdData) {
		return "mp4a"
	}
	size := int(binary.BigEndian.Uint32(stsdData[idx-4 : idx]))
	if size < 12 || idx-4+size > len(stsdData) {
		return "mp4a"
	}
	return string(stsdData[idx+4 : idx+8])
}

// ---------------- sample decryption ----------------

type qcSubsample struct {
	clear     int
	encrypted int
}

func qcAESCTR(key, iv, src []byte) []byte {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil
	}
	ivBuf := make([]byte, qcAESBlock)
	copy(ivBuf, iv)
	out := make([]byte, len(src))
	cipher.NewCTR(block, ivBuf).XORKeyStream(out, src)
	return out
}

func qcDecryptSencSample(key, chunk, iv []byte, subsamples []qcSubsample) []byte {
	if len(subsamples) == 0 {
		return qcAESCTR(key, iv, chunk)
	}
	encBuf := make([]byte, 0, len(chunk))
	segments := make([]qcSubsample, 0, len(subsamples))
	pos := 0
	chunkLen := len(chunk)
	for _, sub := range subsamples {
		clear := sub.clear
		if remain := chunkLen - pos; clear > remain {
			clear = remain
		}
		if clear < 0 {
			clear = 0
		}
		pos += clear
		if pos >= chunkLen {
			break
		}
		enc := sub.encrypted
		if remain := chunkLen - pos; enc > remain {
			enc = remain
		}
		if enc < 0 {
			enc = 0
		}
		encBuf = append(encBuf, chunk[pos:pos+enc]...)
		segments = append(segments, qcSubsample{clear: clear, encrypted: enc})
		pos += enc
		if pos >= chunkLen {
			break
		}
	}
	dec := qcAESCTR(key, iv, encBuf)
	out := make([]byte, 0, len(chunk))
	cursor := 0
	decPos := 0
	for _, seg := range segments {
		out = append(out, chunk[cursor:cursor+seg.clear]...)
		cursor += seg.clear
		if decPos+seg.encrypted <= len(dec) {
			out = append(out, dec[decPos:decPos+seg.encrypted]...)
			decPos += seg.encrypted
		}
		cursor += seg.encrypted
	}
	if cursor < len(chunk) {
		out = append(out, chunk[cursor:]...)
	}
	return out
}

// ---------------- whole-file decryption ----------------

func qcDecryptAudioWithKey(data, keyBytes []byte) ([]byte, error) {
	if len(keyBytes) != 16 {
		return nil, errors.New("invalid aes key length")
	}

	moov := qcFindBox(data, "moov", 0, len(data))
	if moov == nil {
		return nil, errors.New("moov box not found")
	}
	stbl := qcFindBoxDeep(data, "stbl", moov.offset, moov.offset+moov.size)
	if stbl == nil {
		return nil, errors.New("stbl box not found")
	}
	stsz := qcFindBoxDeep(data, "stsz", stbl.offset, stbl.offset+stbl.size)
	if stsz == nil {
		return nil, errors.New("stsz box not found")
	}
	sampleSizes := qcParseStsz(stsz.data)

	senc := qcFindBox(data, "senc", moov.offset+8, moov.offset+moov.size)
	if senc == nil {
		senc = qcFindBox(data, "senc", stbl.offset+8, stbl.offset+stbl.size)
	}
	if senc == nil {
		return nil, errors.New("senc box not found")
	}
	ivSize := qcDefaultPerSampleIVSize(data, stbl.offset, stbl.offset+stbl.size)

	sencData := senc.data
	if len(sencData) < 8 {
		return nil, errors.New("senc box too short")
	}
	if ivSize != 8 && ivSize != 16 {
		ivSize = 8
	}
	flags := binary.BigEndian.Uint32(sencData[0:4]) & 0x00FFFFFF
	sencCount := int(binary.BigEndian.Uint32(sencData[4:8]))
	hasSub := flags&0x02 != 0
	sencPtr := 8
	sencLen := len(sencData)

	mdat := qcFindBox(data, "mdat", 0, len(data))
	if mdat == nil {
		return nil, errors.New("mdat box not found")
	}
	mdatPayloadStart := mdat.offset + 8
	mdatPayloadLen := mdat.size - 8

	out := make([]byte, 0, len(data))
	out = append(out, data[:mdatPayloadStart]...)
	decryptedMdat := make([]byte, 0, mdatPayloadLen)
	readPtr := mdatPayloadStart
	sencIdx := 0
	totalSamples := len(sampleSizes)
	truncated := false
	for i := 0; i < totalSamples; i++ {
		size := sampleSizes[i]
		if readPtr+size > len(data) {
			break
		}
		chunk := data[readPtr : readPtr+size]
		if sencIdx < sencCount {
			if sencPtr+ivSize > sencLen {
				truncated = true
				break
			}
			iv := sencData[sencPtr : sencPtr+ivSize]
			sencPtr += ivSize
			var subsamples []qcSubsample
			if hasSub {
				if sencPtr+2 > sencLen {
					truncated = true
					break
				}
				subCount := int(binary.BigEndian.Uint16(sencData[sencPtr : sencPtr+2]))
				sencPtr += 2
				if sencPtr+subCount*6 > sencLen {
					truncated = true
					break
				}
				for j := 0; j < subCount; j++ {
					subsamples = append(subsamples, qcSubsample{
						clear:     int(binary.BigEndian.Uint16(sencData[sencPtr : sencPtr+2])),
						encrypted: int(binary.BigEndian.Uint32(sencData[sencPtr+2 : sencPtr+6])),
					})
					sencPtr += 6
				}
			}
			sencIdx++
			decryptedMdat = append(decryptedMdat, qcDecryptSencSample(keyBytes, chunk, iv, subsamples)...)
		} else {
			decryptedMdat = append(decryptedMdat, chunk...)
		}
		readPtr += size
	}
	_ = truncated

	if len(decryptedMdat) != mdatPayloadLen {
		return nil, fmt.Errorf("decrypted size mismatch: %d vs %d", len(decryptedMdat), mdatPayloadLen)
	}
	out = append(out, decryptedMdat...)
	tailStart := mdatPayloadStart + mdatPayloadLen
	if tailStart < len(data) {
		out = append(out, data[tailStart:]...)
	}

	// stsd: enca → frma original format.
	if stsd := qcFindBoxDeep(data, "stsd", stbl.offset, stbl.offset+stbl.size); stsd != nil {
		regionEnd := stsd.offset + stsd.size
		if regionEnd > len(out) {
			regionEnd = len(out)
		}
		if stsd.offset >= 0 && stsd.offset < regionEnd {
			region := out[stsd.offset:regionEnd]
			if idx := bytes.Index(region, []byte("enca")); idx >= 0 {
				original := qcEncryptedSampleOriginalFormat(region)
				if len(original) == 4 && stsd.offset+idx+4 <= len(out) {
					copy(out[stsd.offset+idx:stsd.offset+idx+4], original)
				}
			}
		}
	}
	return out, nil
}

func qcDecryptAudio(data []byte, playAuth string) ([]byte, error) {
	key, err := qcKeyBytesFromPlayAuth(playAuth)
	if err != nil {
		return nil, err
	}
	return qcDecryptAudioWithKey(data, key)
}
