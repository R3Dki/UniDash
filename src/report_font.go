package unidash

// Fonts for reports: the Go fonts (golang.org/x/image's, BSD licensed like Go), for Latin, Greek and Cyrillic, drawn
// on PNGs and embedded in PDFs cut down to the glyphs used.
// Characters the Go fonts haven't (Chinese, Japanese, Korean, Arabic, Hebrew, emoji…) come from fonts installed on the
// machine, found in the usual folders and $UNIDASH_FONTS; a character no font has is drawn as a box, and the report
// says which.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

// A face is a font and its size in px. mono is a monospaced font, for logs and code.
type face struct {
	size       float64
	bold, mono bool
}

func (f face) style() int {
	return map[bool]int{false: 0, true: 1}[f.bold] + map[bool]int{false: 0, true: 2}[f.mono]
}

// goFonts are the Go fonts by style: regular, bold, mono, mono (no bold mono: it's rare in reports).
var goFonts = sync.OnceValue(func() (fs [4]*goFont) {
	for i, ttf := range [][]byte{goregular.TTF, gobold.TTF, gomono.TTF, gomono.TTF} {
		f, err := sfnt.Parse(ttf)
		if err != nil {
			panic(err) // they're compiled in: it can't fail
		}
		of, _ := opentype.Parse(ttf)
		fs[i] = &goFont{ttf: ttf, f: f, of: of, upm: float64(f.UnitsPerEm()), name: []string{"GoRegular", "GoBold", "GoMono", "GoMono"}[i]}
	}
	return fs
})

type goFont struct {
	ttf  []byte
	f    *sfnt.Font
	of   *opentype.Font
	upm  float64
	name string

	sys bool // a font installed on the machine, embedded in PDFs as a Type 3 font of its outlines

	mu  sync.Mutex
	buf sfnt.Buffer
	adv map[rune]float64 // advances in em
	gid map[rune]uint16
	hit map[rune]bool // has, as found
}

// glyph returns r's glyph and advance (in em); 0 is the font's box for a character it hasn't.
func (g *goFont) glyph(r rune) (uint16, float64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.adv == nil {
		g.adv, g.gid = map[rune]float64{}, map[rune]uint16{}
	}
	if a, ok := g.adv[r]; ok {
		return g.gid[r], a
	}
	i, _ := g.f.GlyphIndex(&g.buf, r)
	a, _ := g.f.GlyphAdvance(&g.buf, i, fixed.Int26_6(g.upm), font.HintingNone)
	g.gid[r], g.adv[r] = uint16(i), float64(a)/g.upm
	return uint16(i), float64(a) / g.upm
}

func (g *goFont) width(s string) (w float64) {
	for _, r := range s {
		_, a := g.glyph(r)
		w += a
	}
	return w
}

// has says whether g draws r: it has a glyph for it with an outline (color emoji fonts' glyphs have none).
func (g *goFont) has(r rune) bool {
	id, _ := g.glyph(r)
	if id == 0 || unicode.IsSpace(r) {
		return id != 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if ok, seen := g.hit[r]; seen {
		return ok
	}
	if g.hit == nil {
		g.hit = map[rune]bool{}
	}
	segs, err := g.f.LoadGlyph(&g.buf, sfnt.GlyphIndex(id), fixed.Int26_6(g.upm), nil)
	g.hit[r] = err == nil && len(segs) > 0
	return g.hit[r]
}

// outline is glyph id's outline in font units, y going up, as PDF path operators.
func (g *goFont) outline(id uint16) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	segs, err := g.f.LoadGlyph(&g.buf, sfnt.GlyphIndex(id), fixed.Int26_6(g.upm), nil)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	pt := func(p fixed.Point26_6) (float64, float64) { return float64(p.X), -float64(p.Y) } // raw values are font units at this size
	var cx, cy float64
	for _, sg := range segs {
		switch sg.Op {
		case sfnt.SegmentOpMoveTo:
			cx, cy = pt(sg.Args[0])
			fmt.Fprintf(&b, "%s %s m\n", pn(cx), pn(cy))
		case sfnt.SegmentOpLineTo:
			cx, cy = pt(sg.Args[0])
			fmt.Fprintf(&b, "%s %s l\n", pn(cx), pn(cy))
		case sfnt.SegmentOpQuadTo: // as a cubic: PDF has no quadratic curves
			qx, qy := pt(sg.Args[0])
			x, y := pt(sg.Args[1])
			fmt.Fprintf(&b, "%s %s %s %s %s %s c\n", pn(cx+2*(qx-cx)/3), pn(cy+2*(qy-cy)/3), pn(x+2*(qx-x)/3), pn(y+2*(qy-y)/3), pn(x), pn(y))
			cx, cy = x, y
		case sfnt.SegmentOpCubeTo:
			x1, y1 := pt(sg.Args[0])
			x2, y2 := pt(sg.Args[1])
			cx, cy = pt(sg.Args[2])
			fmt.Fprintf(&b, "%s %s %s %s %s %s c\n", pn(x1), pn(y1), pn(x2), pn(y2), pn(cx), pn(cy))
		}
	}
	b.WriteString("f\n")
	return b.String(), nil
}

// ---- fonts installed on the machine

// fontDirs are where installed fonts are looked for, $UNIDASH_FONTS (folders separated by colons) first.
func fontDirs() []string {
	dirs := filepath.SplitList(os.Getenv("UNIDASH_FONTS"))
	dirs = append(dirs, "/usr/share/fonts", "/usr/local/share/fonts", "/Library/Fonts", "/System/Library/Fonts")
	if h, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(h, ".local/share/fonts"), filepath.Join(h, ".fonts"))
	}
	return dirs
}

// fontRank orders font files for filling in characters, lower first: plain sans-serif faces of families that cover
// many scripts (Noto Sans, DejaVu Sans, Droid Sans) before others, bold, italic, light, mono and serif faces last.
func fontRank(path string, own bool) int {
	n := strings.ToLower(filepath.Base(path))
	r := 5
	for i, fam := range []string{"notosans", "dejavusans", "droidsans", "noto", "symbola"} {
		if strings.Contains(n, fam) {
			r = i
			break
		}
	}
	for _, w := range []string{"bold", "italic", "oblique", "light", "thin", "black", "condensed", "medium", "heavy", "semi", "extra"} {
		if strings.Contains(n, w) {
			r += 3
		}
	}
	if strings.Contains(n, "mono") {
		r += 4
	}
	if strings.Contains(n, "serif") {
		r += 2
	}
	if own {
		r -= 100
	}
	return r
}

// fallbacks find installed fonts for characters the Go fonts haven't. Font files are opened and read only when a
// character needs looking for; those that gave one stay open and are asked first next time.
type fallbacks struct {
	mu    sync.Mutex
	files []string
	used  []*goFont
	by    map[rune]*goFont // nil: no font has it
}

var sysFonts = sync.OnceValue(func() *fallbacks {
	fb := &fallbacks{by: map[rune]*goFont{}}
	rank := map[string]int{}
	own := len(filepath.SplitList(os.Getenv("UNIDASH_FONTS")))
	for i, dir := range fontDirs() {
		filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || len(fb.files) >= 20000 {
				return nil
			}
			switch strings.ToLower(filepath.Ext(p)) {
			case ".ttf", ".otf", ".ttc", ".otc":
				if _, seen := rank[p]; !seen {
					rank[p] = fontRank(p, i < own)
					fb.files = append(fb.files, p)
				}
			}
			return nil
		})
	}
	sort.SliceStable(fb.files, func(i, j int) bool {
		a, b := fb.files[i], fb.files[j]
		return rank[a] < rank[b] || rank[a] == rank[b] && a < b
	})
	return fb
})

// font returns an installed font that draws r, or nil.
func (fb *fallbacks) font(r rune) *goFont {
	fb.mu.Lock()
	defer fb.mu.Unlock()
	if g, ok := fb.by[r]; ok {
		return g
	}
	for _, g := range fb.used {
		if g.has(r) {
			fb.by[r] = g
			return g
		}
	}
	for _, p := range fb.files {
		if slices.ContainsFunc(fb.used, func(g *goFont) bool { return g.name == p }) {
			continue
		}
		if g := openFont(p, r); g != nil {
			fb.used = append(fb.used, g)
			fb.by[r] = g
			return g
		}
	}
	fb.by[r] = nil
	return nil
}

// openFont reads the font file at path and returns its face that draws r best (a regular one, for a collection), or
// nil, closing the file, when none does.
func openFont(path string, r rune) *goFont {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	c, err := sfnt.ParseCollectionReaderAt(f)
	if err != nil {
		f.Close()
		return nil
	}
	var best *goFont
	bestRank := 1 << 30
	for i := range min(c.NumFonts(), 64) {
		ft, err := c.Font(i)
		if err != nil {
			continue
		}
		g := &goFont{f: ft, of: ft, upm: float64(ft.UnitsPerEm()), name: path, sys: true}
		if g.upm <= 0 || !g.has(r) {
			continue
		}
		full, _ := ft.Name(nil, sfnt.NameIDFull)
		if rk := fontRank(full, false); rk < bestRank {
			best, bestRank = g, rk
		}
	}
	if best == nil {
		f.Close()
	}
	return best // its file stays open while the font is used
}

// A textRun is a part of a line drawn with one font.
type textRun struct {
	s string
	g *goFont
}

// textRuns splits a line (in visual order) by the font that draws each character: the Go font of style st, else an
// installed font that has it, else the Go font's box, telling miss. Format characters (direction marks, joiners) go.
func textRuns(s string, st int, miss func(rune)) []textRun {
	primary := goFonts()[st]
	var out []textRun
	for _, r := range s {
		if unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Variation_Selector, r) { // U+FE0F asks for an emoji's colours: no glyph of its own
			continue
		}
		g := primary
		if r >= 0x20 && !primary.has(r) {
			if fb := sysFonts().font(r); fb != nil {
				g = fb
			} else if miss != nil {
				miss(r)
			}
		}
		if n := len(out); n > 0 && out[n-1].g == g {
			out[n-1].s += string(r)
		} else {
			out = append(out, textRun{string(r), g})
		}
	}
	return out
}

// missingNote says which characters no font here has, for a report's foot.
func missingNote(miss map[rune]bool) string {
	if len(miss) == 0 {
		return ""
	}
	rs := slices.Sorted(maps.Keys(miss))
	var parts []string
	for _, r := range rs[:min(len(rs), 8)] {
		parts = append(parts, fmt.Sprintf("U+%04X", r))
	}
	more := ""
	if len(rs) > 8 {
		more = fmt.Sprintf(" and %d more", len(rs)-8)
	}
	return "No font on this server has " + strings.Join(parts, ", ") + more + ": they show as boxes (see docs/reports.md)"
}

// ---- TrueType subsets, for PDFs

// subsetTTF returns ttf with only the glyphs in keep (and the ones they're made of) left in; the others stay, empty,
// so glyph numbers don't change and the PDF maps characters to glyphs one to one (CIDToGIDMap /Identity).
// It keeps the tables a PDF reader needs to draw (head, hhea, maxp, hmtx, loca, glyf, cvt, fpgm and prep), and cmap, OS/2 and post (without glyph names), so it's a font file of its own.
func subsetTTF(ttf []byte, keep map[uint16]bool) ([]byte, error) {
	if len(ttf) < 12 {
		return nil, errors.New("not a TrueType font")
	}
	n := int(binary.BigEndian.Uint16(ttf[4:]))
	tables := map[string][]byte{}
	for i := range n {
		e := 12 + 16*i
		if e+16 > len(ttf) {
			return nil, errors.New("truncated font")
		}
		off, ln := binary.BigEndian.Uint32(ttf[e+8:]), binary.BigEndian.Uint32(ttf[e+12:])
		if int(off)+int(ln) > len(ttf) {
			return nil, errors.New("truncated font")
		}
		tables[string(ttf[e:e+4])] = ttf[off : off+ln]
	}
	head, maxp, loca, glyf := tables["head"], tables["maxp"], tables["loca"], tables["glyf"]
	if len(head) < 54 || len(maxp) < 6 || loca == nil || glyf == nil {
		return nil, errors.New("not a TrueType font with outlines")
	}
	glyphs, long := int(binary.BigEndian.Uint16(maxp[4:])), binary.BigEndian.Uint16(head[50:]) == 1
	at := func(i int) (int, int) {
		if long {
			return int(binary.BigEndian.Uint32(loca[4*i:])), int(binary.BigEndian.Uint32(loca[4*i+4:]))
		}
		return 2 * int(binary.BigEndian.Uint16(loca[2*i:])), 2 * int(binary.BigEndian.Uint16(loca[2*i+2:]))
	}
	if need := (glyphs + 1) * map[bool]int{false: 2, true: 4}[long]; len(loca) < need {
		return nil, errors.New("truncated loca table")
	}
	// A composite glyph is made of others: keep those too.
	keep[0] = true
	todo := make([]uint16, 0, len(keep))
	for g := range keep {
		todo = append(todo, g)
	}
	for len(todo) > 0 {
		g := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if int(g) >= glyphs {
			continue
		}
		a, b := at(int(g))
		if b-a < 10 || b > len(glyf) || int16(binary.BigEndian.Uint16(glyf[a:])) >= 0 {
			continue
		}
		for p := a + 10; p+4 <= b; {
			flags, part := binary.BigEndian.Uint16(glyf[p:]), binary.BigEndian.Uint16(glyf[p+2:])
			if !keep[part] {
				keep[part] = true
				todo = append(todo, part)
			}
			p += 4 + map[bool]int{false: 2, true: 4}[flags&1 != 0]
			switch {
			case flags&0x08 != 0:
				p += 2
			case flags&0x40 != 0:
				p += 4
			case flags&0x80 != 0:
				p += 8
			}
			if flags&0x20 == 0 {
				break
			}
		}
	}
	var newGlyf bytes.Buffer
	newLoca := make([]byte, 4*(glyphs+1))
	for g := range glyphs {
		binary.BigEndian.PutUint32(newLoca[4*g:], uint32(newGlyf.Len()))
		if keep[uint16(g)] {
			a, b := at(g)
			if a <= b && b <= len(glyf) {
				newGlyf.Write(glyf[a:b])
				for newGlyf.Len()%4 != 0 {
					newGlyf.WriteByte(0)
				}
			}
		}
	}
	binary.BigEndian.PutUint32(newLoca[4*glyphs:], uint32(newGlyf.Len()))
	newHead := bytes.Clone(head)
	binary.BigEndian.PutUint16(newHead[50:], 1) // long offsets in loca
	binary.BigEndian.PutUint32(newHead[8:], 0)  // checkSumAdjustment: readers don't check it
	out := map[string][]byte{"head": newHead, "loca": newLoca, "glyf": newGlyf.Bytes()}
	for _, t := range []string{"hhea", "maxp", "hmtx", "cvt ", "fpgm", "prep", "cmap", "OS/2"} {
		if tables[t] != nil {
			out[t] = tables[t]
		}
	}
	if p := tables["post"]; len(p) >= 32 { // version 3: the same, without glyph names
		out["post"] = append([]byte{0, 3, 0, 0}, p[4:32]...)
	}
	return writeTTF(out), nil
}

// writeTTF lays tables out as a TrueType file, in tag order as the format asks.
func writeTTF(tables map[string][]byte) []byte {
	tags := make([]string, 0, len(tables))
	for t := range tables {
		tags = append(tags, t)
	}
	sort.Strings(tags)
	n := len(tags)
	sr, es := 1, 0
	for sr*2 <= n {
		sr, es = sr*2, es+1
	}
	var b bytes.Buffer
	hdr := make([]byte, 12+16*n)
	binary.BigEndian.PutUint32(hdr, 0x00010000)
	binary.BigEndian.PutUint16(hdr[4:], uint16(n))
	binary.BigEndian.PutUint16(hdr[6:], uint16(sr*16))
	binary.BigEndian.PutUint16(hdr[8:], uint16(es))
	binary.BigEndian.PutUint16(hdr[10:], uint16(n*16-sr*16))
	off := len(hdr)
	for i, t := range tags {
		data := tables[t]
		e := hdr[12+16*i:]
		copy(e, t)
		binary.BigEndian.PutUint32(e[4:], ttfSum(data))
		binary.BigEndian.PutUint32(e[8:], uint32(off))
		binary.BigEndian.PutUint32(e[12:], uint32(len(data)))
		off += (len(data) + 3) &^ 3
	}
	b.Write(hdr)
	for _, t := range tags {
		b.Write(tables[t])
		for b.Len()%4 != 0 {
			b.WriteByte(0)
		}
	}
	return b.Bytes()
}

func ttfSum(b []byte) (sum uint32) {
	for i := 0; i < len(b); i += 4 {
		var w [4]byte
		copy(w[:], b[i:])
		sum += binary.BigEndian.Uint32(w[:])
	}
	return sum
}
