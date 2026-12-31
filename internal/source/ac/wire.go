package ac

import (
	"encoding/binary"
	"errors"
	"math"
)

// wireField is one decoded protobuf wire field. The AniCh upstream protobuf
// schemas are tiny (see C:\default-workspace\anich\proto_out\proto), so a
// hand-written varint/bytes reader is enough and keeps the backend free of a
// protobuf runtime dependency.
type wireField struct {
	num int
	typ int
	u64 uint64
	b   []byte
}

func parseWire(b []byte) ([]wireField, error) {
	var out []wireField
	for len(b) > 0 {
		key, n := binary.Uvarint(b)
		if n <= 0 {
			return nil, errors.New("bad protobuf field key")
		}
		b = b[n:]
		num := int(key >> 3)
		typ := int(key & 7)
		if num <= 0 {
			return nil, errors.New("bad protobuf field number")
		}
		f := wireField{num: num, typ: typ}
		switch typ {
		case 0:
			v, n := binary.Uvarint(b)
			if n <= 0 {
				return nil, errors.New("bad protobuf varint")
			}
			f.u64 = v
			b = b[n:]
		case 1:
			if len(b) < 8 {
				return nil, errors.New("short protobuf fixed64")
			}
			f.u64 = binary.LittleEndian.Uint64(b[:8])
			b = b[8:]
		case 2:
			l, n := binary.Uvarint(b)
			if n <= 0 || l > uint64(len(b)-n) {
				return nil, errors.New("bad protobuf length")
			}
			b = b[n:]
			f.b = b[:l]
			b = b[l:]
		case 5:
			if len(b) < 4 {
				return nil, errors.New("short protobuf fixed32")
			}
			f.u64 = uint64(binary.LittleEndian.Uint32(b[:4]))
			b = b[4:]
		default:
			return nil, errors.New("unsupported protobuf wire type")
		}
		out = append(out, f)
	}
	return out, nil
}

func asString(f wireField) string { return string(f.b) }
func asBool(f wireField) bool     { return f.u64 != 0 }
func asUint32(f wireField) uint32 { return uint32(f.u64) }
func asDouble(f wireField) float64 {
	return math.Float64frombits(f.u64)
}
