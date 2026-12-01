package unidash

// The PDF canvas: a PDF 1.7 file written by hand. Pages carry vector paths and text; text is in the Go fonts, embedded
// as TrueType subsets of the glyphs used (Type0, Identity-H, with a ToUnicode map so the text can be searched and
// copied), never in a viewer's own fonts, which some viewers haven't. Right-to-left text is drawn in visual order, as
// PDFs keep it, and readers put it back in logical order when it's copied (poppler, pdf.js, PDFium and Acrobat do).
// Images are embedded as JPEG. Each page's drawing is scaled from CSS pixels with y going down, so text gets a flipped
// matrix.

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"hash/fnv"
	"image"
	"image/color"
	"image/jpeg"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"golang.org/x/image/math/fixed"
)

// Page sizes in points.
var pageSizes = map[string][2]float64{"a4": {595.28, 841.89}, "letter": {612, 792}}

type pdfCanvas struct {
	pw, ph, k, margin float64 // page size and margin in points, points per CSS pixel
	page              bytes.Buffer
	objs              map[int][]byte
	next              int
	pages             []int
	glyphs            [4]map[uint16]rune  // Go font glyphs used, by style
	t3                []*t3font           // installed fonts' glyphs used
	miss              map[rune]bool       // characters no font has
	alphas            map[uint8]bool      // ExtGStates used, by alpha
	images            map[image.Image]int // embedded images, as objects
	imgName           map[image.Image]string
	title             string
	created           time.Time
}

const (
	pdfCatalog = 1 + iota
	pdfPages
	pdfResources
	pdfInfo
	pdfFirstFree
)

func newPDFCanvas(pw, ph, k, margin float64, title string) *pdfCanvas {
	return &pdfCanvas{pw: pw, ph: ph, k: k, margin: margin, objs: map[int][]byte{}, next: pdfFirstFree, alphas: map[uint8]bool{}, miss: map[rune]bool{},
		images: map[image.Image]int{}, imgName: map[image.Image]string{}, title: title, created: time.Now()}
}

func (c *pdfCanvas) obj(body []byte) int {
	id := c.next
	c.next++
	c.objs[id] = body
	return id
}

// stream is a compressed stream object's body; extra goes in its dictionary.
func stream(data []byte, extra string) []byte {
	var z bytes.Buffer
	w := zlib.NewWriter(&z)
	w.Write(data)
	w.Close()
	return fmt.Appendf(nil, "<< /Length %d /Filter /FlateDecode %s>>\nstream\n%s\nendstream", z.Len(), extra, z.Bytes())
}

func pn(v float64) string {
	s := strconv.FormatFloat(v, 'f', 2, 64)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	if s == "-0" || s == "" {
		return "0"
	}
	return s
}

// startPage starts a new page, scaled from CSS pixels inside the margin, y going down.
func (c *pdfCanvas) startPage() {
	c.endPage()
	fmt.Fprintf(&c.page, "%s 0 0 %s %s %s cm\n1 J 1 j\n", pn(c.k), pn(-c.k), pn(c.margin), pn(c.ph-c.margin))
}

func (c *pdfCanvas) endPage() {
	if c.page.Len() == 0 {
		return
	}
	content := c.obj(stream(c.page.Bytes(), ""))
	c.pages = append(c.pages, c.obj(fmt.Appendf(nil, "<< /Type /Page /Parent %d 0 R /MediaBox [0 0 %s %s] /Resources %d 0 R /Contents %d 0 R >>",
		pdfPages, pn(c.pw), pn(c.ph), pdfResources, content)))
	c.page.Reset()
}

func (c *pdfCanvas) color(col color.NRGBA, op string) {
	fmt.Fprintf(&c.page, "%s %s %s %s\n", pn(float64(col.R)/255), pn(float64(col.G)/255), pn(float64(col.B)/255), op)
}

// alpha wraps draw in a state with col's transparency, when it has some.
func (c *pdfCanvas) alpha(col color.NRGBA, draw func()) {
	if col.A == 255 {
		draw()
		return
	}
	c.alphas[col.A] = true
	fmt.Fprintf(&c.page, "q /A%d gs\n", col.A)
	draw()
	c.page.WriteString("Q\n")
}

func (c *pdfCanvas) path(p shape) {
	for _, op := range p {
		switch op.op {
		case 'M', 'L':
			fmt.Fprintf(&c.page, "%s %s %c\n", pn(op.pts[0][0]), pn(op.pts[0][1]), map[byte]byte{'M': 'm', 'L': 'l'}[op.op])
		case 'C':
			fmt.Fprintf(&c.page, "%s %s %s %s %s %s c\n", pn(op.pts[0][0]), pn(op.pts[0][1]), pn(op.pts[1][0]), pn(op.pts[1][1]), pn(op.pts[2][0]), pn(op.pts[2][1]))
		case 'Z':
			c.page.WriteString("h\n")
		}
	}
}

func (c *pdfCanvas) fill(p shape, col color.NRGBA) {
	if col.A == 0 || len(p) == 0 {
		return
	}
	c.alpha(col, func() {
		c.color(col, "rg")
		c.path(p)
		c.page.WriteString("f\n")
	})
}

func (c *pdfCanvas) stroke(p shape, col color.NRGBA, width float64) {
	if col.A == 0 || len(p) == 0 {
		return
	}
	c.alpha(col, func() {
		c.color(col, "RG")
		fmt.Fprintf(&c.page, "%s w\n", pn(width))
		c.path(p)
		c.page.WriteString("S\n")
	})
}

func (c *pdfCanvas) clip(b rect) {
	fmt.Fprintf(&c.page, "q %s %s %s %s re W n\n", pn(b.x), pn(b.y), pn(b.w), pn(b.h))
}

func (c *pdfCanvas) unclip() { c.page.WriteString("Q\n") }

func (c *pdfCanvas) width(s string, f face) (w float64) {
	for _, r := range textRuns(visual(s), f.style(), nil) {
		w += r.g.width(r.s) * f.size
	}
	return w
}

// text draws each run of s with its font: the Go font's subset, or an installed font as a Type 3 font of its glyphs'
// outlines, each code a byte, so 255 glyphs to a font. A line with right-to-left text is drawn in visual order: no
// /ActualText in logical order, as readers turn right-to-left text round again when they copy it.
func (c *pdfCanvas) text(x, y float64, s string, f face, col color.NRGBA) {
	if s == "" || col.A == 0 {
		return
	}
	st := min(f.style(), 2) // bold mono is the mono font
	show := func(font, hex string) {
		fmt.Fprintf(&c.page, "BT /%s %s Tf 1 0 0 -1 %s %s Tm <%s> Tj ET\n", font, pn(f.size), pn(x), pn(y), hex)
	}
	c.alpha(col, func() {
		c.color(col, "rg")
		for _, r := range textRuns(visual(s), st, func(r rune) { c.miss[r] = true }) {
			switch {
			case !r.g.sys:
				if c.glyphs[st] == nil {
					c.glyphs[st] = map[uint16]rune{}
				}
				var h strings.Builder
				for _, ch := range r.s {
					id, _ := r.g.glyph(ch)
					c.glyphs[st][id] = ch
					fmt.Fprintf(&h, "%04X", id)
				}
				show("G"+strconv.Itoa(st), h.String())
				x += r.g.width(r.s) * f.size
			default:
				t := c.type3(r.g)
				chunk, h := -1, strings.Builder{}
				flush := func() {
					if h.Len() > 0 {
						show(fmt.Sprintf("T%d_%d", t.n, chunk), h.String())
					}
				}
				run := ""
				for _, ch := range r.s {
					id, _ := r.g.glyph(ch)
					at, ok := t.at[id]
					if !ok {
						at = [2]int{len(t.ids) / 255, len(t.ids)%255 + 1}
						t.at[id] = at
						t.ids, t.runes = append(t.ids, id), append(t.runes, ch)
					}
					if at[0] != chunk {
						flush()
						x += r.g.width(run) * f.size
						chunk, run = at[0], ""
						h.Reset()
					}
					fmt.Fprintf(&h, "%02X", at[1])
					run += string(ch)
				}
				flush()
				x += r.g.width(run) * f.size
			}
		}
	})
}

// t3font is an installed font's glyphs used in this PDF, numbered in order: glyph i is code i%255+1 of font i/255.
type t3font struct {
	n     int
	g     *goFont
	at    map[uint16][2]int // glyph → font, code
	ids   []uint16
	runes []rune
}

func (c *pdfCanvas) type3(g *goFont) *t3font {
	for _, t := range c.t3 {
		if t.g == g {
			return t
		}
	}
	t := &t3font{n: len(c.t3), g: g, at: map[uint16][2]int{}}
	c.t3 = append(c.t3, t)
	return t
}

// embedType3 adds a Type 3 font with glyphs ids (code 1, 2…) of g, drawn from their outlines, and returns its object.
func (c *pdfCanvas) embedType3(g *goFont, ids []uint16, runes []rune) int {
	var procs, diffs, widths, cmap strings.Builder
	for i, id := range ids {
		path, err := g.outline(id)
		if err != nil {
			path = ""
		}
		_, a := g.glyph(runes[i])
		box := pn(g.upm) // generous: the glyph is drawn in the text's color, as d1 says, whatever its size
		proc := c.obj(stream([]byte(fmt.Sprintf("%s 0 -%s -%s %s %s d1\n%s", pn(a*g.upm), box, box, pn(2*g.upm), box, path)), ""))
		fmt.Fprintf(&procs, " /g%d %d 0 R", i+1, proc)
		fmt.Fprintf(&diffs, " /g%d", i+1)
		fmt.Fprintf(&widths, " %s", pn(a*g.upm))
		fmt.Fprintf(&cmap, "<%02X> <%s>\n", i+1, unicodeHex(runes[i]))
	}
	toUnicode := c.obj(stream([]byte("/CIDInit /ProcSet findresource begin\n12 dict begin\nbegincmap\n/CIDSystemInfo << /Registry (Adobe) /Ordering (UCS) /Supplement 0 >> def\n"+
		"/CMapName /Adobe-Identity-UCS def\n/CMapType 2 def\n1 begincodespacerange\n<00> <FF>\nendcodespacerange\n"+
		fmt.Sprintf("%d beginbfchar\n%sendbfchar\n", len(ids), cmap.String())+"endcmap\nCMapName currentdict /CMap defineresource pop\nend\nend\n"), ""))
	k := strconv.FormatFloat(1/g.upm, 'f', 8, 64) // pn's two decimals would make it 0
	return c.obj(fmt.Appendf(nil, "<< /Type /Font /Subtype /Type3 /FontBBox [0 0 0 0] /FontMatrix [%s 0 0 %s 0 0] /CharProcs <<%s >> /Encoding << /Type /Encoding /Differences [1%s] >> /FirstChar 1 /LastChar %d /Widths [%s] /Resources << >> /ToUnicode %d 0 R >>",
		k, k, procs.String(), diffs.String(), len(ids), widths.String(), toUnicode))
}

// image draws img filling b, embedded once however often it's drawn: a photo (opaque) as JPEG, anything see-through
// (a weather map's colors, cut to the earth's outline) as lossless pixels with an alpha mask; smoothed when stretched.
func (c *pdfCanvas) image(b rect, img image.Image) {
	name, ok := c.imgName[img]
	if !ok {
		r := img.Bounds()
		if o, _ := img.(interface{ Opaque() bool }); o != nil && o.Opaque() {
			var j bytes.Buffer
			if jpeg.Encode(&j, img, &jpeg.Options{Quality: 82}) != nil {
				return
			}
			c.images[img] = c.obj(fmt.Appendf(nil, "<< /Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /DCTDecode /Length %d >>\nstream\n%s\nendstream",
				r.Dx(), r.Dy(), j.Len(), j.Bytes()))
		} else {
			rgb, alpha := make([]byte, 0, 3*r.Dx()*r.Dy()), make([]byte, 0, r.Dx()*r.Dy())
			for y := r.Min.Y; y < r.Max.Y; y++ {
				for x := r.Min.X; x < r.Max.X; x++ {
					p := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
					rgb, alpha = append(rgb, p.R, p.G, p.B), append(alpha, p.A)
				}
			}
			dims := fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height %d /BitsPerComponent 8 /Interpolate true ", r.Dx(), r.Dy())
			mask := c.obj(stream(alpha, dims+"/ColorSpace /DeviceGray "))
			c.images[img] = c.obj(stream(rgb, dims+fmt.Sprintf("/ColorSpace /DeviceRGB /SMask %d 0 R ", mask)))
		}
		name = "I" + strconv.Itoa(len(c.imgName))
		c.imgName[img] = name
	}
	// the image space is 1 × 1 with y up, and the page's y goes down
	fmt.Fprintf(&c.page, "q %s 0 0 %s %s %s cm /%s Do Q\n", pn(b.w), pn(-b.h), pn(b.x), pn(b.y+b.h), name)
}

// finish ends the last page and returns the file.
func (c *pdfCanvas) finish() []byte {
	c.endPage()
	var res strings.Builder
	res.WriteString("<< /ProcSet [/PDF /Text /ImageC] /Font <<")
	for i, used := range c.glyphs {
		if len(used) > 0 {
			fmt.Fprintf(&res, " /G%d %d 0 R", i, c.embed(goFonts()[i], used))
		}
	}
	for _, t := range c.t3 {
		for chunk := 0; chunk*255 < len(t.ids); chunk++ {
			a, b := chunk*255, min(len(t.ids), chunk*255+255)
			fmt.Fprintf(&res, " /T%d_%d %d 0 R", t.n, chunk, c.embedType3(t.g, t.ids[a:b], t.runes[a:b]))
		}
	}
	res.WriteString(" >> /ExtGState <<")
	for _, a := range slices.Sorted(maps.Keys(c.alphas)) {
		fmt.Fprintf(&res, " /A%d << /ca %s /CA %s >>", a, pn(float64(a)/255), pn(float64(a)/255))
	}
	res.WriteString(" >> /XObject <<")
	for img, name := range c.imgName {
		fmt.Fprintf(&res, " /%s %d 0 R", name, c.images[img])
	}
	res.WriteString(" >> >>")
	c.objs[pdfResources] = []byte(res.String())
	kids := make([]string, len(c.pages))
	for i, p := range c.pages {
		kids[i] = strconv.Itoa(p) + " 0 R"
	}
	c.objs[pdfPages] = fmt.Appendf(nil, "<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(c.pages))
	c.objs[pdfCatalog] = fmt.Appendf(nil, "<< /Type /Catalog /Pages %d 0 R >>", pdfPages)
	c.objs[pdfInfo] = fmt.Appendf(nil, "<< /Title %s /Producer (UniDash) /CreationDate (D:%s) >>", pdfText(c.title), c.created.UTC().Format("20060102150405Z"))

	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n")
	offsets := make([]int, c.next)
	for id := 1; id < c.next; id++ {
		offsets[id] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", id, c.objs[id])
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", c.next)
	for id := 1; id < c.next; id++ {
		fmt.Fprintf(&b, "%010d 00000 n \n", offsets[id])
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root %d 0 R /Info %d 0 R >>\nstartxref\n%d\n%%%%EOF\n", c.next, pdfCatalog, pdfInfo, xref)
	return b.Bytes()
}

// unicodeHex is what a glyph of r reads as, for ToUnicode maps: r in UTF-16, an Arabic letter's joined form as the
// letter itself (and lam-alef as lam and alef), so copied and searched text has the letters people type.
func unicodeHex(r rune) string {
	var h strings.Builder
	for _, x := range utf16.Encode(unshape(r)) {
		fmt.Fprintf(&h, "%04X", x)
	}
	return h.String()
}

// pdfText is s as a PDF text string: UTF-16 with a byte order mark, in hex.
func pdfText(s string) string {
	var h strings.Builder
	h.WriteString("<FEFF")
	for _, u := range utf16.Encode([]rune(s)) {
		fmt.Fprintf(&h, "%04X", u)
	}
	return h.String() + ">"
}

// embed adds a Go font cut down to the glyphs used, as a Type0 font, and returns its object.
func (c *pdfCanvas) embed(g *goFont, used map[uint16]rune) int {
	keep := map[uint16]bool{}
	ids := make([]int, 0, len(used))
	for id := range used {
		keep[id] = true
		ids = append(ids, int(id))
	}
	sort.Ints(ids)
	sub, err := subsetTTF(g.ttf, keep)
	if err != nil {
		sub = g.ttf // the whole font still works, only bigger
	}
	h := fnv.New32a()
	for _, id := range ids {
		fmt.Fprint(h, id, ",")
	}
	tag := []byte("AAAAAA")
	for i, n := 0, h.Sum32(); i < 6; i, n = i+1, n/26 {
		tag[i] = byte('A' + n%26)
	}
	name := string(tag) + "+" + g.name
	file := c.obj(stream(sub, fmt.Sprintf("/Length1 %d ", len(sub))))
	em := func(v float64) string { return pn(v * 1000 / g.upm) }
	bounds, _ := g.f.Bounds(&g.buf, fixed.Int26_6(g.upm), 0)
	desc := c.obj(fmt.Appendf(nil, "<< /Type /FontDescriptor /FontName /%s /Flags 32 /FontBBox [%s %s %s %s] /ItalicAngle 0 /Ascent %s /Descent %s /CapHeight %s /StemV 80 /FontFile2 %d 0 R >>",
		name, em(float64(bounds.Min.X)), em(float64(-bounds.Max.Y)), em(float64(bounds.Max.X)), em(float64(-bounds.Min.Y)),
		em(float64(-bounds.Min.Y)), em(float64(-bounds.Max.Y)), em(float64(-bounds.Min.Y)*0.7), file))
	var w, cmap strings.Builder
	for _, id := range ids {
		_, a := g.glyph(used[uint16(id)])
		fmt.Fprintf(&w, "%d [%s] ", id, pn(a*1000))
	}
	cmap.WriteString("/CIDInit /ProcSet findresource begin\n12 dict begin\nbegincmap\n/CIDSystemInfo << /Registry (Adobe) /Ordering (UCS) /Supplement 0 >> def\n" +
		"/CMapName /Adobe-Identity-UCS def\n/CMapType 2 def\n1 begincodespacerange\n<0000> <FFFF>\nendcodespacerange\n")
	for i := 0; i < len(ids); i += 100 {
		part := ids[i:min(i+100, len(ids))]
		fmt.Fprintf(&cmap, "%d beginbfchar\n", len(part))
		for _, id := range part {
			fmt.Fprintf(&cmap, "<%04X> <%s>\n", id, unicodeHex(used[uint16(id)]))
		}
		cmap.WriteString("endbfchar\n")
	}
	cmap.WriteString("endcmap\nCMapName currentdict /CMap defineresource pop\nend\nend\n")
	toUnicode := c.obj(stream([]byte(cmap.String()), ""))
	cid := c.obj(fmt.Appendf(nil, "<< /Type /Font /Subtype /CIDFontType2 /BaseFont /%s /CIDSystemInfo << /Registry (Adobe) /Ordering (Identity) /Supplement 0 >> /FontDescriptor %d 0 R /DW 1000 /W [%s] /CIDToGIDMap /Identity >>",
		name, desc, w.String()))
	return c.obj(fmt.Appendf(nil, "<< /Type /Font /Subtype /Type0 /BaseFont /%s /Encoding /Identity-H /DescendantFonts [%d 0 R] /ToUnicode %d 0 R >>", name, cid, toUnicode))
}
