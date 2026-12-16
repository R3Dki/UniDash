package unidash

import (
	"os/exec"
	"strings"
	"testing"
)

// unmaskQR reads a code's format bits, checks they say level M, and takes its mask off the data modules.
func unmaskQR(t *testing.T, m [][]bool) [][]bool {
	b := 0
	for i, p := range [][2]int{{8, 0}, {8, 1}, {8, 2}, {8, 3}, {8, 4}, {8, 5}, {8, 7}, {8, 8}, {7, 8}, {5, 8}, {4, 8}, {3, 8}, {2, 8}, {1, 8}, {0, 8}} {
		if m[p[1]][p[0]] {
			b |= 1 << i
		}
	}
	b ^= 0x5412
	if b>>13 != 0 {
		t.Fatalf("format bits %015b: not level M", b)
	}
	q := newQRMatrix((len(m) - 17) / 4)
	q.dark = m
	q.mask(b >> 10 & 7)
	return q.dark
}

// TestQR checks the encoder against qrencode, where it's installed: the same modules once each code's mask is off
// (the mask chosen may differ, which any reader takes).
func TestQR(t *testing.T) {
	if _, err := qrEncode(make([]byte, 2400)); err == nil {
		t.Error("2400 bytes fit")
	}
	if svg, err := qrSVG("otpauth://totp/UniDash:alice?secret=JBSWY3DPEHPK3PXP"); err != nil || !strings.HasPrefix(svg, "<svg") {
		t.Fatalf("svg: %v", err)
	}
	if _, err := exec.LookPath("qrencode"); err != nil {
		t.Skip("qrencode isn't installed to compare with")
	}
	for _, s := range []string{"hello", "otpauth://totp/UniDash%20dash.example.com:alice@example.com?issuer=UniDash&secret=JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP",
		strings.Repeat("x", 150), strings.Repeat("abcdefghij", 40), strings.Repeat("q", 1200), strings.Repeat("z", 2331)} {
		out, err := exec.Command("qrencode", "-8", "-l", "M", "-m", "0", "-t", "ASCII", s).Output()
		if err != nil {
			t.Fatal(err)
		}
		var want [][]bool
		for _, line := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
			var row []bool
			for i := 0; i < len(line); i += 2 {
				row = append(row, line[i] == '#')
			}
			want = append(want, row)
		}
		got, err := qrEncode([]byte(s))
		if err != nil || len(got) != len(want) {
			t.Fatalf("%d bytes: %d modules, want %d (%v)", len(s), len(got), len(want), err)
		}
		a, b := unmaskQR(t, want), unmaskQR(t, got)
		for y := range a {
			for x := range a {
				if a[y][x] != b[y][x] && !(x == 8 && y <= 8 || y == 8 && x <= 8 || x == 8 && y >= len(a)-8 || y == 8 && x >= len(a)-8) { // the format bits name each one's mask
					t.Fatalf("%d bytes: module %d,%d differs", len(s), x, y)
				}
			}
		}
	}
}
