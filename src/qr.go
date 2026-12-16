package unidash

// A QR code encoder for two-factor setup links (totp.go): byte mode, error correction level M, versions 1–40, the
// mask with the lowest penalty. Only the standard library, after the way Nayuki's QR code generator lays it out.

import (
	"errors"
	"fmt"
	"strings"
)

// Level M, by version: error correction bytes per block, and blocks.
var (
	qrECC    = [41]int{0, 10, 16, 26, 18, 24, 16, 18, 22, 22, 26, 30, 22, 22, 24, 24, 28, 28, 26, 26, 26, 26, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28}
	qrBlocks = [41]int{0, 1, 1, 1, 2, 2, 4, 4, 4, 5, 5, 5, 8, 9, 9, 10, 10, 11, 13, 14, 16, 17, 17, 18, 20, 21, 23, 25, 26, 28, 29, 31, 33, 35, 37, 38, 40, 43, 45, 47, 49}
)

// qrRawModules is how many modules of a version hold data and error correction, remainder bits included.
func qrRawModules(v int) int {
	n := (16*v+128)*v + 64
	if v >= 2 {
		a := v/7 + 2
		n -= (25*a-10)*a - 55
		if v >= 7 {
			n -= 36
		}
	}
	return n
}

func qrDataBytes(v int) int { return qrRawModules(v)/8 - qrECC[v]*qrBlocks[v] }

// qrEncode returns the modules of the smallest QR code holding data, true for dark, without the quiet zone.
func qrEncode(data []byte) ([][]bool, error) {
	v := 1
	for ; v <= 40; v++ {
		lenBits := 8
		if v >= 10 {
			lenBits = 16
		}
		if 4+lenBits+8*len(data) <= qrDataBytes(v)*8 {
			break
		}
	}
	if v > 40 {
		return nil, errors.New("too long for a QR code")
	}
	// The bits: byte mode, the length, the data, up to 4 zeros, then padding bytes.
	var bits []bool
	put := func(x, n int) {
		for i := n - 1; i >= 0; i-- {
			bits = append(bits, x>>i&1 == 1)
		}
	}
	put(4, 4)
	if v >= 10 {
		put(len(data), 16)
	} else {
		put(len(data), 8)
	}
	for _, b := range data {
		put(int(b), 8)
	}
	capBits := qrDataBytes(v) * 8
	put(0, min(4, capBits-len(bits)))
	put(0, (8-len(bits)%8)%8)
	for pad := 0xEC; len(bits) < capBits; pad ^= 0xEC ^ 0x11 {
		put(pad, 8)
	}
	cw := make([]byte, len(bits)/8)
	for i, b := range bits {
		if b {
			cw[i/8] |= 1 << (7 - i%8)
		}
	}
	// Split into blocks, add each one's error correction, interleave.
	nb, ecc, raw := qrBlocks[v], qrECC[v], qrRawModules(v)/8
	short, shortLen := nb-raw%nb, raw/nb
	div := rsDivisor(ecc)
	var blocks [][]byte
	for i, k := 0, 0; i < nb; i++ {
		n := shortLen - ecc
		if i >= short {
			n++
		}
		dat := cw[k : k+n]
		k += n
		b := append(append([]byte{}, dat...), rsRemainder(dat, div)...)
		if i < short {
			b = append(b[:n], append([]byte{0}, b[n:]...)...) // a place holder, so all blocks line up
		}
		blocks = append(blocks, b)
	}
	var out []byte
	for i := range blocks[0] {
		for j, b := range blocks {
			if i != shortLen-ecc || j >= short {
				out = append(out, b[i])
			}
		}
	}
	q := newQRMatrix(v)
	q.place(out)
	best, bestScore := 0, -1
	for m := range 8 {
		q.mask(m)
		q.format(m)
		if s := q.penalty(); bestScore < 0 || s < bestScore {
			best, bestScore = m, s
		}
		q.mask(m) // undo
	}
	q.mask(best)
	q.format(best)
	return q.dark, nil
}

func rsMul(x, y byte) byte {
	var z byte
	for i := 7; i >= 0; i-- {
		z = z<<1 ^ (z>>7)*0x1D
		z ^= (y >> i & 1) * x
	}
	return z
}

func rsDivisor(deg int) []byte {
	r := make([]byte, deg)
	r[deg-1] = 1
	root := byte(1)
	for range deg {
		for j := range r {
			r[j] = rsMul(r[j], root)
			if j+1 < len(r) {
				r[j] ^= r[j+1]
			}
		}
		root = rsMul(root, 2)
	}
	return r
}

func rsRemainder(data, div []byte) []byte {
	r := make([]byte, len(div))
	for _, b := range data {
		f := b ^ r[0]
		copy(r, r[1:])
		r[len(r)-1] = 0
		for i := range r {
			r[i] ^= rsMul(div[i], f)
		}
	}
	return r
}

type qrMatrix struct {
	size     int
	dark, fn [][]bool // fn: a function module, which data and masks leave alone
}

func newQRMatrix(v int) *qrMatrix {
	n := 17 + 4*v
	q := &qrMatrix{size: n}
	for range n {
		q.dark, q.fn = append(q.dark, make([]bool, n)), append(q.fn, make([]bool, n))
	}
	for i := range n { // timing patterns
		q.set(6, i, i%2 == 0)
		q.set(i, 6, i%2 == 0)
	}
	for _, c := range [][2]int{{3, 3}, {n - 4, 3}, {3, n - 4}} { // finders, with their separators
		for dy := -4; dy <= 4; dy++ {
			for dx := -4; dx <= 4; dx++ {
				x, y := c[0]+dx, c[1]+dy
				if x >= 0 && x < n && y >= 0 && y < n {
					d := max(abs(dx), abs(dy))
					q.set(x, y, d != 2 && d != 4)
				}
			}
		}
	}
	if v > 1 { // alignment patterns
		na := v/7 + 2
		step := (v*8 + na*3 + 5) / (na*4 - 4) * 2
		pos := make([]int, na)
		pos[0] = 6
		for i, p := na-1, n-7; i >= 1; i, p = i-1, p-step {
			pos[i] = p
		}
		for i, x := range pos {
			for j, y := range pos {
				if i == 0 && j == 0 || i == 0 && j == na-1 || i == na-1 && j == 0 {
					continue
				}
				for dy := -2; dy <= 2; dy++ {
					for dx := -2; dx <= 2; dx++ {
						q.set(x+dx, y+dy, max(abs(dx), abs(dy)) != 1)
					}
				}
			}
		}
	}
	q.format(0) // reserves its modules; the mask's are drawn later
	if v >= 7 {
		rem := v
		for range 12 {
			rem = rem<<1 ^ (rem>>11)*0x1F25
		}
		b := v<<12 | rem
		for i := range 18 {
			bit := b>>i&1 == 1
			a, c := n-11+i%3, i/3
			q.set(a, c, bit)
			q.set(c, a, bit)
		}
	}
	return q
}

func abs(x int) int { return max(x, -x) }

func (q *qrMatrix) set(x, y int, dark bool) {
	q.dark[y][x], q.fn[y][x] = dark, true
}

// format draws the format bits: level M and the mask.
func (q *qrMatrix) format(mask int) {
	data := 0<<3 | mask // M is 00
	rem := data
	for range 10 {
		rem = rem<<1 ^ (rem>>9)*0x537
	}
	b := (data<<10 | rem) ^ 0x5412
	bit := func(i int) bool { return b>>i&1 == 1 }
	n := q.size
	for i := range 6 {
		q.set(8, i, bit(i))
	}
	q.set(8, 7, bit(6))
	q.set(8, 8, bit(7))
	q.set(7, 8, bit(8))
	for i := 9; i < 15; i++ {
		q.set(14-i, 8, bit(i))
	}
	for i := range 8 {
		q.set(n-1-i, 8, bit(i))
	}
	for i := 8; i < 15; i++ {
		q.set(8, n-15+i, bit(i))
	}
	q.set(8, n-8, true)
}

// place lays the codewords out in the zigzag, from the bottom right.
func (q *qrMatrix) place(data []byte) {
	i, n := 0, q.size
	for right := n - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		for vert := range n {
			for j := range 2 {
				x, y := right-j, vert
				if (right+1)&2 == 0 {
					y = n - 1 - vert
				}
				if !q.fn[y][x] && i < len(data)*8 {
					q.dark[y][x] = data[i>>3]>>(7-i&7)&1 == 1
					i++
				}
			}
		}
	}
}

func (q *qrMatrix) mask(m int) {
	for y := range q.size {
		for x := range q.size {
			var flip bool
			switch m {
			case 0:
				flip = (x+y)%2 == 0
			case 1:
				flip = y%2 == 0
			case 2:
				flip = x%3 == 0
			case 3:
				flip = (x+y)%3 == 0
			case 4:
				flip = (x/3+y/2)%2 == 0
			case 5:
				flip = x*y%2+x*y%3 == 0
			case 6:
				flip = (x*y%2+x*y%3)%2 == 0
			case 7:
				flip = ((x+y)%2+x*y%3)%2 == 0
			}
			if flip && !q.fn[y][x] {
				q.dark[y][x] = !q.dark[y][x]
			}
		}
	}
}

// penalty scores how hard the code is to read, as the standard counts it: runs of one colour, 2×2 blocks,
// finder-like patterns, and an uneven balance of dark and light.
func (q *qrMatrix) penalty() int {
	n, score, darkN := q.size, 0, 0
	at := func(x, y int, col bool) bool {
		if col {
			x, y = y, x
		}
		return q.dark[y][x]
	}
	for _, col := range []bool{false, true} {
		for y := range n {
			var line strings.Builder
			run := 0
			for x := range n {
				d := at(x, y, col)
				if x > 0 && d == at(x-1, y, col) {
					run++
				} else {
					run = 1
				}
				if run == 5 {
					score += 3
				} else if run > 5 {
					score++
				}
				if d {
					line.WriteByte('1')
				} else {
					line.WriteByte('0')
				}
			}
			s := line.String()
			for _, p := range []string{"00001011101", "10111010000"} {
				for i := 0; ; {
					k := strings.Index(s[i:], p)
					if k < 0 {
						break
					}
					score += 40
					i += k + 1
				}
			}
		}
	}
	for y := range n {
		for x := range n {
			d := q.dark[y][x]
			if d {
				darkN++
			}
			if x < n-1 && y < n-1 && d == q.dark[y][x+1] && d == q.dark[y+1][x] && d == q.dark[y+1][x+1] {
				score += 3
			}
		}
	}
	total := n * n
	k := (abs(darkN*20-total*10)+total-1)/total - 1
	return score + max(k, 0)*10
}

// qrSVG draws data as a QR code, an SVG with a 4-module quiet zone.
func qrSVG(data string) (string, error) {
	m, err := qrEncode([]byte(data))
	if err != nil {
		return "", err
	}
	n := len(m) + 8
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" shape-rendering="crispEdges"><rect width="%d" height="%d" fill="#fff"/><path fill="#000" d="`, n, n, n, n)
	for y, row := range m {
		for x, d := range row {
			if d {
				fmt.Fprintf(&b, "M%d %dh1v1h-1z", x+4, y+4)
			}
		}
	}
	b.WriteString(`"/></svg>`)
	return b.String(), nil
}
