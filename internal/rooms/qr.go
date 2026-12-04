package rooms

import (
	"fmt"
	"strings"
)

// qrResult is the pure-Go port of src/qr.php::qr_matrix (return shape).
type qrResult struct {
	Size    int
	Modules [][]bool
	Version int
	ECC     string
	Mask    int
}

type qrSpec struct {
	totalData, eccPerBlock   int
	block1Data, block2Data   int
	block1Count, block2Count int
}

var qrTable = map[int][4][6]int{
	1:  {{19, 7, 19, 0, 1, 0}, {16, 10, 16, 0, 1, 0}, {13, 13, 13, 0, 1, 0}, {9, 17, 9, 0, 1, 0}},
	2:  {{34, 10, 34, 0, 1, 0}, {28, 16, 28, 0, 1, 0}, {22, 22, 22, 0, 1, 0}, {16, 28, 16, 0, 1, 0}},
	3:  {{55, 15, 55, 0, 1, 0}, {44, 26, 44, 0, 1, 0}, {34, 18, 17, 0, 2, 0}, {26, 22, 13, 0, 2, 0}},
	4:  {{80, 20, 80, 0, 1, 0}, {64, 18, 32, 0, 2, 0}, {48, 26, 24, 0, 2, 0}, {36, 16, 9, 0, 4, 0}},
	5:  {{108, 26, 108, 0, 1, 0}, {86, 24, 43, 0, 2, 0}, {62, 18, 15, 16, 2, 2}, {46, 22, 11, 12, 2, 2}},
	6:  {{136, 18, 68, 0, 2, 0}, {108, 16, 27, 0, 4, 0}, {76, 24, 19, 0, 4, 0}, {60, 28, 15, 0, 4, 0}},
	7:  {{156, 20, 78, 0, 2, 0}, {124, 18, 31, 0, 4, 0}, {88, 18, 14, 15, 2, 4}, {66, 26, 13, 14, 4, 1}},
	8:  {{194, 24, 97, 0, 2, 0}, {154, 22, 38, 39, 2, 2}, {110, 22, 18, 19, 4, 2}, {86, 26, 14, 15, 4, 2}},
	9:  {{232, 30, 116, 0, 2, 0}, {182, 22, 36, 37, 3, 2}, {132, 20, 16, 17, 4, 4}, {100, 24, 12, 13, 4, 4}},
	10: {{274, 18, 68, 69, 2, 2}, {216, 26, 43, 44, 4, 1}, {154, 24, 19, 20, 6, 2}, {122, 28, 15, 16, 6, 2}},
}

const (
	poly11D = 0x11D
)

var (
	gfExp [512]int
	gfLog [256]int
	gfOK  bool
)

func gfTables() {
	if gfOK {
		return
	}
	x := 1
	for i := 0; i < 255; i++ {
		gfExp[i] = x
		gfLog[x] = i
		x <<= 1
		if x&0x100 != 0 {
			x ^= poly11D
		}
	}
	for i := 255; i < 512; i++ {
		gfExp[i] = gfExp[i-255]
	}
	gfOK = true
}

func gfMul(a, b int) int {
	if a == 0 || b == 0 {
		return 0
	}
	return gfExp[gfLog[a]+gfLog[b]]
}

func qrGenPoly(degree int) []int {
	gfTables()
	poly := []int{1}
	for i := 0; i < degree; i++ {
		next := make([]int, len(poly)+1)
		for j, coef := range poly {
			next[j] ^= coef
			next[j+1] ^= gfMul(coef, gfExp[i])
		}
		poly = next
	}
	return poly
}

func qrRSEncode(data []int, eccLen int) []int {
	gen := qrGenPoly(eccLen)
	res := make([]int, eccLen)
	for _, b := range data {
		factor := b ^ res[0]
		copy(res, res[1:])
		res[eccLen-1] = 0
		if factor != 0 {
			for i := 1; i < len(gen); i++ {
				res[i-1] ^= gfMul(gen[i], factor)
			}
		}
	}
	return res
}

func qrAlignment(version int) []int {
	if version == 1 {
		return nil
	}
	table := map[int][]int{
		2: {6, 18}, 3: {6, 22}, 4: {6, 26}, 5: {6, 30}, 6: {6, 34},
		7: {6, 22, 38}, 8: {6, 24, 42}, 9: {6, 26, 46}, 10: {6, 28, 50},
	}
	if v, ok := table[version]; ok {
		return v
	}
	return []int{6, 22 + (version-7)*4}
}

func eccIndex(ecc string) int {
	switch ecc {
	case "L":
		return 0
	case "M":
		return 1
	case "Q":
		return 2
	default:
		return 3
	}
}

// qrMatrix ports qr_matrix(): Model 2, byte mode, versions 1-10.
func qrMatrix(text, ecc string) (*qrResult, error) {
	gfTables()
	ecc = strings.ToUpper(ecc)
	if ecc != "L" && ecc != "M" && ecc != "Q" && ecc != "H" {
		ecc = "M"
	}
	data := []byte(text)
	length := len(data)

	version := 0
	for v := 1; v <= 10; v++ {
		countBits := 8
		if v >= 10 {
			countBits = 16
		}
		capacity := qrTable[v][eccIndex(ecc)][0] * 8
		if 4+countBits+length*8 <= capacity {
			version = v
			break
		}
	}
	if version == 0 {
		return nil, fmt.Errorf("内容过长，超出二维码版本 10 的容量（%d 字节）", length)
	}
	spec := qrTable[version][eccIndex(ecc)]
	totalData := spec[0]
	eccPerBlock := spec[1]
	block1Data, block2Data := spec[2], spec[3]
	block1Count, block2Count := spec[4], spec[5]

	// bit stream: mode(0100) + count + data
	bits := []int{0, 1, 0, 0}
	countBits := 8
	if version >= 10 {
		countBits = 16
	}
	for i := countBits - 1; i >= 0; i-- {
		bits = append(bits, (length>>uint(i))&1)
	}
	for _, b := range data {
		for i := 7; i >= 0; i-- {
			bits = append(bits, int(b>>uint(i))&1)
		}
	}
	capacityBits := totalData * 8
	term := capacityBits - len(bits)
	if term > 4 {
		term = 4
	}
	for i := 0; i < term; i++ {
		bits = append(bits, 0)
	}
	for len(bits)%8 != 0 {
		bits = append(bits, 0)
	}
	pad := [][]int{{1, 1, 1, 0, 1, 1, 0, 0}, {0, 0, 0, 1, 0, 0, 0, 1}}
	pi := 0
	for len(bits) < capacityBits {
		bits = append(bits, pad[pi%2]...)
		pi++
	}
	codewords := make([]int, 0, totalData)
	for p := 0; p+8 <= len(bits); p += 8 {
		v := 0
		for k := 0; k < 8; k++ {
			v = v<<1 | bits[p+k]
		}
		codewords = append(codewords, v)
	}

	// blocks + RS + interleave
	type block struct {
		data []int
		ecc  []int
	}
	var blocks []block
	pos := 0
	for _, specPair := range [][2]int{{block1Count, block1Data}, {block2Count, block2Data}} {
		count, size := specPair[0], specPair[1]
		for b := 0; b < count; b++ {
			if size == 0 {
				continue
			}
			if pos+size > len(codewords) {
				return nil, fmt.Errorf("qr: data underflow")
			}
			chunk := append([]int(nil), codewords[pos:pos+size]...)
			pos += size
			blocks = append(blocks, block{data: chunk, ecc: qrRSEncode(chunk, eccPerBlock)})
		}
	}
	maxData := 0
	for _, b := range blocks {
		if len(b.data) > maxData {
			maxData = len(b.data)
		}
	}
	interleaved := make([]int, 0, totalData+eccPerBlock*len(blocks))
	for i := 0; i < maxData; i++ {
		for _, b := range blocks {
			if i < len(b.data) {
				interleaved = append(interleaved, b.data[i])
			}
		}
	}
	for i := 0; i < eccPerBlock; i++ {
		for _, b := range blocks {
			if i < len(b.ecc) {
				interleaved = append(interleaved, b.ecc[i])
			}
		}
	}

	size := version*4 + 17
	// -1 = empty, 0 = light, 1 = dark
	m := make([][]int8, size)
	for i := range m {
		m[i] = make([]int8, size)
		for j := range m[i] {
			m[i][j] = -1
		}
	}

	placeFinder := func(r, c int) {
		for dr := -1; dr <= 7; dr++ {
			for dc := -1; dc <= 7; dc++ {
				rr, cc := r+dr, c+dc
				if rr < 0 || rr >= size || cc < 0 || cc >= size {
					continue
				}
				inRing := (dr >= 0 && dr <= 6 && (dc == 0 || dc == 6)) ||
					(dc >= 0 && dc <= 6 && (dr == 0 || dr == 6))
				inCore := dr >= 2 && dr <= 4 && dc >= 2 && dc <= 4
				if inRing || inCore {
					m[rr][cc] = 1
				} else {
					m[rr][cc] = 0
				}
			}
		}
	}
	placeFinder(0, 0)
	placeFinder(0, size-7)
	placeFinder(size-7, 0)

	for i := 8; i < size-8; i++ {
		v := int8(0)
		if i%2 == 0 {
			v = 1
		}
		m[6][i] = v
		m[i][6] = v
	}
	align := qrAlignment(version)
	for _, r := range align {
		for _, c := range align {
			if (r <= 8 && c <= 8) || (r <= 8 && c >= size-9) || (r >= size-9 && c <= 8) {
				continue
			}
			for dr := -2; dr <= 2; dr++ {
				for dc := -2; dc <= 2; dc++ {
					ring := dr
					if ring < 0 {
						ring = -ring
					}
					if dc > ring {
						ring = dc
					}
					if -dc > ring {
						ring = -dc
					}
					if ring != 1 {
						m[r+dr][c+dc] = 1
					} else {
						m[r+dr][c+dc] = 0
					}
				}
			}
		}
	}
	m[size-8][8] = 1
	for i := 0; i < 9; i++ {
		if m[8][i] == -1 {
			m[8][i] = 0
		}
		if m[i][8] == -1 {
			m[i][8] = 0
		}
	}
	for i := 0; i < 8; i++ {
		if m[8][size-1-i] == -1 {
			m[8][size-1-i] = 0
		}
		if m[size-1-i][8] == -1 {
			m[size-1-i][8] = 0
		}
	}
	if m[8][size-8] == -1 {
		m[8][size-8] = 0
	}
	if version >= 7 {
		for i := 0; i < 6; i++ {
			for j := 0; j < 3; j++ {
				m[size-11+j][i] = 0
				m[i][size-11+j] = 0
			}
		}
	}

	// data fill (zig-zag, bottom-up, skipping the timing column)
	bitIndex := 0
	totalBits := len(interleaved) * 8
	bitAt := func(idx int) bool {
		if idx >= totalBits {
			return false
		}
		b := interleaved[idx/8]
		return (b>>uint(7-idx%8))&1 == 1
	}
	col := size - 1
	upward := true
	for col > 0 {
		if col == 6 {
			col--
		}
		for i := 0; i < size; i++ {
			row := i
			if upward {
				row = size - 1 - i
			}
			for _, c := range []int{col, col - 1} {
				if c < 0 || m[row][c] != -1 {
					continue
				}
				if bitAt(bitIndex) {
					m[row][c] = 1
				} else {
					m[row][c] = 0
				}
				bitIndex++
			}
		}
		col -= 2
		upward = !upward
	}

	reserved := map[int]bool{}
	mark := func(r, c int) {
		if m[r][c] != -1 {
			reserved[r*size+c] = true
		}
	}
	for i := 0; i < 9; i++ {
		mark(8, i)
		mark(i, 8)
	}
	for i := 0; i < 8; i++ {
		mark(8, size-1-i)
		mark(size-1-i, 8)
	}
	mark(8, size-8)
	if version >= 7 {
		for i := 0; i < 6; i++ {
			for j := 0; j < 3; j++ {
				mark(size-11+j, i)
				mark(i, size-11+j)
			}
		}
	}
	_ = reserved

	funcMask := func(r, c int) bool {
		if r == 6 || c == 6 {
			return true
		}
		if r < 9 && c < 9 {
			return true
		}
		if r < 9 && c >= size-8 {
			return true
		}
		if r >= size-8 && c < 9 {
			return true
		}
		if version >= 7 {
			if r < 6 && c >= size-11 {
				return true
			}
			if c < 6 && r >= size-11 {
				return true
			}
		}
		for _, ar := range align {
			for _, ac := range align {
				if (ar <= 8 && ac <= 8) || (ar <= 8 && ac >= size-9) || (ar >= size-9 && ac <= 8) {
					continue
				}
				d1, d2 := r-ar, c-ac
				if d1 < 0 {
					d1 = -d1
				}
				if d2 < 0 {
					d2 = -d2
				}
				if d1 <= 2 && d2 <= 2 {
					return true
				}
			}
		}
		return false
	}

	eccValue := map[string]int{"L": 1, "M": 0, "Q": 3, "H": 2}
	formatBools := func(mask int) []bool {
		data := (eccValue[ecc] << 3) | mask
		rem := data
		for i := 0; i < 10; i++ {
			rem = (rem << 1) ^ (((rem >> 9) & 1) * 0x537)
		}
		val := ((data << 10) | rem) ^ 0x5412
		out := make([]bool, 15)
		for i := 0; i < 15; i++ {
			out[i] = (val>>uint(14-i))&1 == 1
		}
		return out
	}
	versionBools := func(v int) []bool {
		rem := v
		for i := 0; i < 12; i++ {
			rem = (rem << 1) ^ (((rem >> 11) & 1) * 0x1F25)
		}
		val := (v << 12) | rem
		out := make([]bool, 18)
		for i := 0; i < 18; i++ {
			out[i] = (val>>uint(17-i))&1 == 1
		}
		return out
	}

	var best [][]bool
	bestMask := 0
	bestScore := int(^uint(0) >> 1)
	for mask := 0; mask < 8; mask++ {
		cand := make([][]int8, size)
		for r := 0; r < size; r++ {
			cand[r] = append([]int8(nil), m[r]...)
		}
		for r := 0; r < size; r++ {
			for c := 0; c < size; c++ {
				if funcMask(r, c) {
					continue
				}
				var invert bool
				switch mask {
				case 0:
					invert = (r+c)%2 == 0
				case 1:
					invert = r%2 == 0
				case 2:
					invert = c%3 == 0
				case 3:
					invert = (r+c)%3 == 0
				case 4:
					invert = (r/2+c/3)%2 == 0
				case 5:
					invert = (r*c)%2+(r*c)%3 == 0
				case 6:
					invert = ((r*c)%2+(r*c)%3)%2 == 0
				default:
					invert = ((r+c)%2+(r*c)%3)%2 == 0
				}
				if invert {
					if cand[r][c] == 1 {
						cand[r][c] = 0
					} else {
						cand[r][c] = 1
					}
				}
			}
		}
		set := func(r, c int, v bool) {
			if v {
				cand[r][c] = 1
			} else {
				cand[r][c] = 0
			}
		}
		fb := formatBools(mask)
		for i := 0; i < 6; i++ {
			set(8, i, fb[i])
		}
		set(8, 7, fb[6])
		set(8, 8, fb[7])
		set(7, 8, fb[8])
		for i := 9; i < 15; i++ {
			set(14-i, 8, fb[i])
		}
		for i := 0; i < 7; i++ {
			set(size-1-i, 8, fb[i])
		}
		for i := 7; i < 15; i++ {
			set(8, size-15+i, fb[i])
		}
		cand[size-8][8] = 1
		if version >= 7 {
			vb := versionBools(version)
			for i := 0; i < 18; i++ {
				set(size-11+i/3, i%3, vb[i])
				set(i%3, size-11+i/3, vb[i])
			}
		}
		mods := make([][]bool, size)
		for r := 0; r < size; r++ {
			mods[r] = make([]bool, size)
			for c := 0; c < size; c++ {
				mods[r][c] = cand[r][c] == 1
			}
		}
		score := qrPenalty(mods, size)
		if score < bestScore {
			bestScore = score
			best = mods
			bestMask = mask
		}
	}

	return &qrResult{Size: size, Modules: best, Version: version, ECC: ecc, Mask: bestMask}, nil
}

// qrPenalty is the standard 4-rule mask penalty.
func qrPenalty(m [][]bool, size int) int {
	score := 0
	for r := 0; r < size; r++ {
		run := 1
		for c := 1; c < size; c++ {
			if m[r][c] == m[r][c-1] {
				run++
			} else {
				if run >= 5 {
					score += 3 + (run - 5)
				}
				run = 1
			}
		}
		if run >= 5 {
			score += 3 + (run - 5)
		}
	}
	for c := 0; c < size; c++ {
		run := 1
		for r := 1; r < size; r++ {
			if m[r][c] == m[r-1][c] {
				run++
			} else {
				if run >= 5 {
					score += 3 + (run - 5)
				}
				run = 1
			}
		}
		if run >= 5 {
			score += 3 + (run - 5)
		}
	}
	for r := 0; r < size-1; r++ {
		for c := 0; c < size-1; c++ {
			v := m[r][c]
			if v == m[r][c+1] && v == m[r+1][c] && v == m[r+1][c+1] {
				score += 3
			}
		}
	}
	pattern := [7]bool{true, false, true, true, true, false, true}
	checkLine := func(line []bool) {
		n := len(line)
		for i := 0; i+7 <= n; i++ {
			ok := true
			for j := 0; j < 7; j++ {
				if line[i+j] != pattern[j] {
					ok = false
					break
				}
			}
			if !ok {
				continue
			}
			before := 0
			for k := i - 1; k >= 0 && !line[k]; k-- {
				before++
			}
			after := 0
			for k := i + 7; k < n && !line[k]; k++ {
				after++
			}
			if before >= 4 || after >= 4 {
				score += 40
			}
		}
	}
	for r := 0; r < size; r++ {
		checkLine(m[r])
	}
	for c := 0; c < size; c++ {
		col := make([]bool, size)
		for r := 0; r < size; r++ {
			col[r] = m[r][c]
		}
		checkLine(col)
	}
	dark := 0
	for r := 0; r < size; r++ {
		for c := 0; c < size; c++ {
			if m[r][c] {
				dark++
			}
		}
	}
	ratio := float64(dark) * 100 / float64(size*size)
	dev := ratio - 50
	if dev < 0 {
		dev = -dev
	}
	score += int(dev/5) * 10
	return score
}
