package unidash

// Right-to-left text in reports: Arabic letters shaped into their joined forms (Unicode's presentation forms, which
// the fonts reports use have) and each line put in visual order by the Unicode bidirectional algorithm, so Hebrew and
// Arabic read right to left among left-to-right text, on PDFs and PNGs alike.
// shortcut: presentation forms cover Arabic, Persian and Urdu's common letters, not ligatures beyond lam-alef or
// marks' positions; shape with the fonts' own tables (GSUB, GPOS) if reports need more.

import (
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/bidi"
)

// arabicForms are each joining letter's isolated form, followed in Unicode by its final, initial and medial forms
// (only isolated and final for dual false: letters that don't join to the next).
var arabicForms = map[rune]struct {
	iso  rune
	dual bool
}{
	0x0621: {0xFE80, false}, 0x0622: {0xFE81, false}, 0x0623: {0xFE83, false}, 0x0624: {0xFE85, false}, 0x0625: {0xFE87, false},
	0x0626: {0xFE89, true}, 0x0627: {0xFE8D, false}, 0x0628: {0xFE8F, true}, 0x0629: {0xFE93, false}, 0x062A: {0xFE95, true},
	0x062B: {0xFE99, true}, 0x062C: {0xFE9D, true}, 0x062D: {0xFEA1, true}, 0x062E: {0xFEA5, true}, 0x062F: {0xFEA9, false},
	0x0630: {0xFEAB, false}, 0x0631: {0xFEAD, false}, 0x0632: {0xFEAF, false}, 0x0633: {0xFEB1, true}, 0x0634: {0xFEB5, true},
	0x0635: {0xFEB9, true}, 0x0636: {0xFEBD, true}, 0x0637: {0xFEC1, true}, 0x0638: {0xFEC5, true}, 0x0639: {0xFEC9, true},
	0x063A: {0xFECD, true}, 0x0641: {0xFED1, true}, 0x0642: {0xFED5, true}, 0x0643: {0xFED9, true}, 0x0644: {0xFEDD, true},
	0x0645: {0xFEE1, true}, 0x0646: {0xFEE5, true}, 0x0647: {0xFEE9, true}, 0x0648: {0xFEED, false}, 0x0649: {0xFEEF, false},
	0x064A: {0xFEF1, true},
	// Persian and Urdu, in Presentation Forms-A
	0x067E: {0xFB56, true}, 0x0686: {0xFB7A, true}, 0x0698: {0xFB8A, false}, 0x06A9: {0xFB8E, true}, 0x06AF: {0xFB92, true},
	0x06CC: {0xFBFC, true},
}

// lamAlef are the ligatures of lam with each alef: isolated, then final.
var lamAlef = map[rune]rune{0x0622: 0xFEF5, 0x0623: 0xFEF7, 0x0625: 0xFEF9, 0x0627: 0xFEFB}

const tatweel = 0x0640 // joins on both sides, and stays as it is

// transparent marks (harakat) sit on a letter and don't break its joining.
func transparent(r rune) bool {
	return r >= 0x064B && r <= 0x065F || r == 0x0670 || unicode.Is(unicode.Mn, r)
}

// shapeArabic gives Arabic letters their forms by their neighbours: isolated, final, initial or medial.
func shapeArabic(s string) string {
	rs := []rune(s)
	joinsNext := func(r rune) bool { f, ok := arabicForms[r]; return ok && f.dual || r == tatweel }
	joinsPrev := func(r rune) bool { _, ok := arabicForms[r]; return ok && r != 0x0621 || r == tatweel }
	neighbour := func(i, step int) rune { // the nearest letter that isn't a mark
		for i += step; i >= 0 && i < len(rs); i += step {
			if !transparent(rs[i]) {
				return rs[i]
			}
		}
		return 0
	}
	var b strings.Builder
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		f, ok := arabicForms[r]
		if !ok || r == 0x0621 {
			b.WriteRune(r)
			continue
		}
		prev := joinsNext(neighbour(i, -1))
		if r == 0x0644 { // lam then alef: one ligature
			j := i + 1
			for j < len(rs) && transparent(rs[j]) {
				j++
			}
			if j < len(rs) && lamAlef[rs[j]] != 0 {
				lig := lamAlef[rs[j]]
				if prev {
					lig++
				}
				b.WriteRune(lig)
				b.WriteString(string(rs[i+1 : j])) // its marks
				i = j
				continue
			}
		}
		next := f.dual && joinsPrev(neighbour(i, 1))
		switch {
		case prev && next:
			b.WriteRune(f.iso + 3)
		case prev:
			b.WriteRune(f.iso + 1)
		case next:
			b.WriteRune(f.iso + 2)
		default:
			b.WriteRune(f.iso)
		}
	}
	return b.String()
}

// unshaped are the joined forms back to their letters, for copying text out of a PDF.
var unshaped = func() map[rune][]rune {
	m := map[rune][]rune{}
	for r, f := range arabicForms {
		m[f.iso], m[f.iso+1] = []rune{r}, []rune{r}
		if f.dual {
			m[f.iso+2], m[f.iso+3] = []rune{r}, []rune{r}
		}
	}
	for alef, lig := range lamAlef { // in visual order, as the glyph is: readers turn the run round, lam first again
		m[lig], m[lig+1] = []rune{alef, 0x0644}, []rune{alef, 0x0644}
	}
	return m
}()

// unshape is the letters a shaped form stands for: itself for anything else.
func unshape(r rune) []rune {
	if rs, ok := unshaped[r]; ok {
		return rs
	}
	return []rune{r}
}

// rtl says whether s has right-to-left letters.
func rtl(s string) bool {
	for _, r := range s {
		if r >= 0x0590 && r <= 0x08FF || r >= 0xFB1D && r <= 0xFDFF || r >= 0xFE70 && r <= 0xFEFF {
			return true
		}
	}
	return false
}

// visual is a line of text as it's drawn, left to right: Arabic shaped, and runs of right-to-left text reversed (with
// their brackets mirrored), in the order the bidirectional algorithm gives them. Text without right-to-left letters is
// as it was.
func visual(s string) (out string) {
	if !rtl(s) {
		return s
	}
	s = shapeArabic(s)
	defer func() {
		if recover() != nil { // x/text's bidi is young: a line it can't order is drawn as written
			out = s
		}
	}()
	var p bidi.Paragraph
	if _, err := p.SetString(s); err != nil {
		return s
	}
	o, err := p.Order()
	if err != nil {
		return s
	}
	base := bidi.LeftToRight // the paragraph's direction: its first strong letter's
	for _, r := range s {
		if pr, _ := bidi.LookupRune(r); pr.Class() == bidi.L {
			break
		} else if c := pr.Class(); c == bidi.R || c == bidi.AL {
			base = bidi.RightToLeft
			break
		}
	}
	// Levels by run: x/text gives each run's direction, not its embedding level, so numbers after right-to-left text
	// in a left-to-right line count as level 2, as rule I2 makes them, and left-to-right text in a right-to-left line
	// as 2 too. shortcut: no explicit embeddings or isolates (LRE, RLI…); they're rare in dashboards' text.
	type cluster struct {
		rs    []rune
		level int
	}
	var cs []cluster
	prevStrong := base
	for i := range o.NumRuns() {
		r := o.Run(i)
		text, lvl := r.String(), 0
		switch {
		case r.Direction() == bidi.RightToLeft:
			lvl, prevStrong = 1, bidi.RightToLeft
		case base == bidi.RightToLeft:
			lvl = 2
		case numeric(text) && prevStrong == bidi.RightToLeft:
			lvl = 2
		default:
			prevStrong = bidi.LeftToRight
		}
		for _, ch := range text {
			if lvl%2 == 1 {
				if m, ok := mirrored[ch]; ok {
					ch = m
				}
			}
			if transparent(ch) && len(cs) > 0 { // a mark stays after its letter, where fonts put it back over it
				cs[len(cs)-1].rs = append(cs[len(cs)-1].rs, ch)
				continue
			}
			cs = append(cs, cluster{[]rune{ch}, lvl})
		}
	}
	// rule L2: from the highest level down to 1, reverse every stretch at that level or above
	for lvl := 2; lvl >= 1; lvl-- {
		for i := 0; i < len(cs); {
			if cs[i].level < lvl {
				i++
				continue
			}
			j := i
			for j < len(cs) && cs[j].level >= lvl {
				j++
			}
			slices.Reverse(cs[i:j])
			i = j
		}
	}
	var b strings.Builder
	for _, c := range cs {
		b.WriteString(string(c.rs))
	}
	return b.String()
}

// numeric says whether a run is a number: digits and what goes with them (separators, signs, spaces).
func numeric(s string) bool {
	return strings.TrimFunc(s, func(r rune) bool {
		return unicode.IsDigit(r) || unicode.IsSpace(r) || strings.ContainsRune("+-.,:/%", r)
	}) == "" &&
		strings.ContainsFunc(s, unicode.IsDigit)
}

var mirrored = map[rune]rune{'(': ')', ')': '(', '[': ']', ']': '[', '{': '}', '}': '{', '<': '>', '>': '<', '«': '»', '»': '«'}
