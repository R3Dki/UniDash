package unidash

// The PNG canvas: Go's image packages, shapes filled with antialiasing by golang.org/x/image/vector and text drawn
// with the Go fonts. Strokes are filled too: a quad along each piece of a line and a dot at each joint (round joins
// and caps), all wound the same way so overlaps add up instead of cancelling.

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/vector"
)

type pngCanvas struct {
	img   *image.RGBA
	k     float64 // image pixels per CSS pixel
	clips []image.Rectangle
	faces map[faceKey]font.Face // its own: faces aren't safe to share between renders
	miss  map[rune]bool         // characters no font has
}

type faceKey struct {
	g    *goFont
	size float64
}

func newPNGCanvas(w, h int, k float64, bg color.NRGBA) *pngCanvas {
	c := &pngCanvas{img: image.NewRGBA(image.Rect(0, 0, w, h)), k: k, faces: map[faceKey]font.Face{}, miss: map[rune]bool{}}
	r, g, b, a := bg.RGBA()
	px := []uint8{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8), uint8(a >> 8)}
	for i := 0; i < len(c.img.Pix); i += 4 {
		copy(c.img.Pix[i:], px)
	}
	return c
}

func (c *pngCanvas) encode() ([]byte, error) {
	var b bytes.Buffer
	err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&b, c.img)
	return b.Bytes(), err
}

func (c *pngCanvas) bounds() image.Rectangle {
	if len(c.clips) > 0 {
		return c.clips[len(c.clips)-1]
	}
	return c.img.Bounds()
}

func (c *pngCanvas) clip(b rect) {
	r := image.Rect(int(math.Floor(b.x*c.k)), int(math.Floor(b.y*c.k)), int(math.Ceil((b.x+b.w)*c.k)), int(math.Ceil((b.y+b.h)*c.k)))
	c.clips = append(c.clips, r.Intersect(c.bounds()))
}

func (c *pngCanvas) unclip() {
	if len(c.clips) > 0 {
		c.clips = c.clips[:len(c.clips)-1]
	}
}

// image draws img stretched over b (in CSS pixels), smoothly, within the clip.
func (c *pngCanvas) image(b rect, img image.Image) {
	dst := image.Rect(int(math.Round(b.x*c.k)), int(math.Round(b.y*c.k)), int(math.Round((b.x+b.w)*c.k)), int(math.Round((b.y+b.h)*c.k)))
	xdraw.BiLinear.Scale(c.img.SubImage(c.bounds()).(*image.RGBA), dst, img, img.Bounds(), xdraw.Over, nil)
}

// raster fills polygons (in CSS pixels) with col, within the clip.
func (c *pngCanvas) raster(polys [][][2]float64, col color.NRGBA) {
	if col.A == 0 || len(polys) == 0 {
		return
	}
	x0, y0, x1, y1 := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	for _, pl := range polys {
		for _, q := range pl {
			x0, y0, x1, y1 = min(x0, q[0]), min(y0, q[1]), max(x1, q[0]), max(y1, q[1])
		}
	}
	r := image.Rect(int(math.Floor(x0*c.k)), int(math.Floor(y0*c.k)), int(math.Ceil(x1*c.k))+1, int(math.Ceil(y1*c.k))+1).Intersect(c.bounds())
	if r.Empty() {
		return
	}
	z := vector.NewRasterizer(r.Dx(), r.Dy())
	ox, oy := float64(r.Min.X), float64(r.Min.Y)
	for _, pl := range polys {
		for i, q := range pl {
			x, y := float32(q[0]*c.k-ox), float32(q[1]*c.k-oy)
			if i == 0 {
				z.MoveTo(x, y)
			} else {
				z.LineTo(x, y)
			}
		}
		z.ClosePath()
	}
	z.Draw(c.img, r, image.NewUniform(col), image.Point{})
}

func (c *pngCanvas) fill(p shape, col color.NRGBA) {
	polys, _ := p.flatten(0.25 / c.k)
	c.raster(polys, col)
}

func (c *pngCanvas) stroke(p shape, col color.NRGBA, width float64) {
	hw := width / 2
	lines, _ := p.flatten(0.25 / c.k)
	var polys [][][2]float64
	dot := func(q [2]float64) { // wound like the quads below
		n := max(8, int(hw*c.k*3))
		pl := make([][2]float64, n)
		for i := range n {
			a := -2 * math.Pi * float64(i) / float64(n)
			pl[i] = [2]float64{q[0] + hw*math.Cos(a), q[1] + hw*math.Sin(a)}
		}
		polys = append(polys, pl)
	}
	for _, pl := range lines {
		for i := 1; i < len(pl); i++ {
			a, b := pl[i-1], pl[i]
			l := math.Hypot(b[0]-a[0], b[1]-a[1])
			if l < 1e-9 {
				continue
			}
			nx, ny := -(b[1]-a[1])/l*hw, (b[0]-a[0])/l*hw
			polys = append(polys, [][2]float64{{a[0] + nx, a[1] + ny}, {b[0] + nx, b[1] + ny}, {b[0] - nx, b[1] - ny}, {a[0] - nx, a[1] - ny}})
		}
		if hw*c.k > 0.6 { // thin lines need no joints
			for _, q := range pl {
				dot(q)
			}
		}
	}
	c.raster(polys, col)
}

func (c *pngCanvas) width(s string, f face) (w float64) {
	for _, r := range textRuns(visual(s), f.style(), nil) {
		w += r.g.width(r.s) * f.size
	}
	return w
}

func (c *pngCanvas) face(g *goFont, size float64) font.Face {
	k := faceKey{g, size}
	if c.faces[k] == nil {
		c.faces[k], _ = opentype.NewFace(g.of, &opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingNone})
	}
	return c.faces[k]
}

func (c *pngCanvas) text(x, y float64, s string, f face, col color.NRGBA) {
	if s == "" || col.A == 0 {
		return
	}
	dst := c.img.SubImage(c.bounds()).(*image.RGBA)
	for _, r := range textRuns(visual(s), f.style(), func(r rune) { c.miss[r] = true }) {
		d := font.Drawer{Dst: dst, Src: image.NewUniform(col), Face: c.face(r.g, f.size*c.k),
			Dot: fixed.Point26_6{X: fixed.Int26_6(x * c.k * 64), Y: fixed.Int26_6(y * c.k * 64)}}
		d.DrawString(r.s)
		x += r.g.width(r.s) * f.size
	}
}
