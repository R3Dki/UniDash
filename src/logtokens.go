package unidash

// Token filters: a log chunk's filter column holds a Bloom filter of the tokens in its lines (tokenFilter), so a search
// for a literal (|= "…", or the literal parts a regexp must match) reads only the chunks that may hold it. A filter only
// ever says "maybe", so the rules are about never missing a line:
//
//   - A token is a longest run of letters, digits and runes with other cases (unicode.SimpleFold moves them), as UTF-8
//     decodes the line (an invalid byte is U+FFFD, not a token rune). Runes are compared by the smallest of their case
//     folds, the set Go's (?i) matches: filters are without case and serve |= and |~ "(?i)…" alike, and a rune is a
//     token rune exactly when every rune it folds to is.
//   - A filter keeps a token shorter than longToken whole, and of a longer one (an id, say) the n-grams winnowing picks:
//     of each run of gramWindow n-grams in it, the one with the smallest hash. Any piece of a long token that is
//     longToken runes or more holds whole runs of n-grams, which pick the same there, so a piece is found too.
//   - So a literal is checked by the picked n-grams of its long runs of token runes, and by its short tokens only where
//     a rune that isn't a token's bounds them on each side inside it: at its edge, "abc" of "abc-12" may be part of a
//     longer token ("xabc-123"). A regexp's ^ and $ (the text's or a line's start or end) bound a token too. A |=
//     literal that isn't valid UTF-8 says nothing: it may start or end inside a rune of the line, which then decodes
//     differently.

import (
	"math"
	"math/bits"
	"regexp"
	"regexp/syntax"
	"slices"
	"unicode"
	"unicode/utf8"
)

const (
	// tokenFilterMark is set in the first byte of a token filter, with its number of hashes; a trace id filter's first
	// byte is its number of hashes alone (spanstore.go).
	tokenFilterMark = 0x80
	gramRunes       = 8                          // a long token's n-grams are this many runes
	gramWindow      = 8                          // of each run of this many n-grams, the one with the smallest hash is kept
	longToken       = gramRunes + gramWindow - 1 // the shortest token kept as n-grams, not whole
	tokenHashStart  = 14695981039346656037       // FNV-1a's
	gramHashStart   = tokenHashStart ^ 0x5bd1e995
)

// tokenRune says whether r is part of tokens.
func tokenRune(r rune) bool {
	if r < utf8.RuneSelf {
		return '0' <= r && r <= '9' || 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z'
	}
	return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.SimpleFold(r) != r
}

// foldRune is the smallest rune r folds to: the same for every case of a letter.
func foldRune(r rune) rune {
	if r < utf8.RuneSelf {
		if 'a' <= r && r <= 'z' {
			r -= 'a' - 'A'
		}
		return r
	}
	m := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		m = min(m, f)
	}
	return m
}

// asciiFold is foldRune of each ASCII token rune, 0 for the others.
var asciiFold = func() (t [utf8.RuneSelf]byte) {
	for c := range t {
		if tokenRune(rune(c)) {
			t[c] = byte(foldRune(rune(c)))
		}
	}
	return t
}()

// runesHash is FNV-1a over the UTF-8 of folded runes, from start: the same everywhere and in every version, as filters
// are kept.
func runesHash(start uint64, rs []rune) uint64 {
	const prime = 1099511628211
	h := start
	var b [utf8.UTFMax]byte
	for _, r := range rs {
		if r < utf8.RuneSelf {
			h = (h ^ uint64(r)) * prime
			continue
		}
		for _, c := range b[:utf8.EncodeRune(b[:], r)] {
			h = (h ^ uint64(c)) * prime
		}
	}
	return h
}

// A tokenizer turns text into what a filter keeps of its tokens (keys), with space to use again.
type tokenizer struct {
	runes []rune
	grams []uint64
}

// keys calls fn with what a filter keeps of a token made of these folded runes: its hash if it's short, else its
// n-grams' that winnowing picks (fn may get one twice).
func (tz *tokenizer) keys(t []rune, fn func(h uint64)) {
	if len(t) < longToken {
		fn(runesHash(tokenHashStart, t))
		return
	}
	tz.grams = tz.grams[:0]
	for i := 0; i+gramRunes <= len(t); i++ {
		tz.grams = append(tz.grams, runesHash(gramHashStart, t[i:i+gramRunes]))
	}
	var last uint64
	for i := 0; i+gramWindow <= len(tz.grams); i++ {
		if m := slices.Min(tz.grams[i : i+gramWindow]); i == 0 || m != last {
			fn(m)
			last = m
		}
	}
}

// line calls fn with the keys of each token of s.
func (tz *tokenizer) line(s string, fn func(h uint64)) {
	tz.runes = tz.runes[:0]
	for i := 0; i < len(s); {
		r, w := rune(asciiFold[s[i]&0x7f]), 1
		if s[i] >= utf8.RuneSelf {
			if r, w = utf8.DecodeRuneInString(s[i:]); tokenRune(r) {
				r = foldRune(r)
			} else {
				r = 0
			}
		}
		i += w
		if r != 0 {
			tz.runes = append(tz.runes, r)
		} else if len(tz.runes) > 0 {
			tz.keys(tz.runes, fn)
			tz.runes = tz.runes[:0]
		}
	}
	if len(tz.runes) > 0 {
		tz.keys(tz.runes, fn)
	}
}

// tokenProbe is where a key sets bits: the first place and the step between them.
func tokenProbe(h uint64) (uint64, uint64) { return mix64(h), mix64(h^0x9e3779b97f4a7c15) | 1 }

// tokenFilter is a Bloom filter of the keys of the lines' tokens: its number of hashes with tokenFilterMark, then 10
// bits a key (about 1% false positives), but at most 2% of the lines' bytes, which lines full of random ids reach.
func tokenFilter(entries []logEntry) []byte {
	var tz tokenizer
	var hs []uint64
	add := func(h uint64) { hs = append(hs, h) }
	size := 0
	for i := range entries {
		size += len(entries[i].line)
		tz.line(entries[i].line, add)
	}
	// How many keys differ, without sorting them (half the work): from the bits one hash a key sets in a filter of
	// the largest size, m ln(m / bits not set).
	most := max(64, size*8/50)
	f := bloomFilter(hs, most, 1)
	m, unset := float64(len(f)-1)*8, 0.0
	for _, c := range f[1:] {
		unset += float64(8 - bits.OnesCount8(c))
	}
	if unset == 0 {
		return f // full: as good as it gets
	}
	n := max(1, m*math.Log(m/unset))
	size = min(most, int(10*n))
	k := min(7, max(1, int(math.Round(math.Ln2*float64(size)/n)))) // the fewest false positives
	if size == most && k == 1 {
		return f
	}
	return bloomFilter(hs, size, k)
}

// bloomFilter is a token filter of at least size bits (and 64) with k hashes a key.
func bloomFilter(keys []uint64, size, k int) []byte {
	f := make([]byte, 1+(max(64, size)+7)/8)
	f[0] = tokenFilterMark | byte(k)
	n := uint64(len(f)-1) * 8
	for _, h := range keys {
		p, step := tokenProbe(h)
		for range k {
			f[1+p%n/8] |= 1 << (p % n % 8)
			p += step
		}
	}
	return f
}

// tokenFilterHas says whether a chunk with filter f may hold key h: anything, without a token filter.
func tokenFilterHas(f []byte, h uint64) bool {
	if len(f) < 2 || f[0]&tokenFilterMark == 0 {
		return true
	}
	n := uint64(len(f)-1) * 8
	p, step := tokenProbe(h)
	for range f[0] &^ tokenFilterMark {
		if f[1+p%n/8]&(1<<(p%n%8)) == 0 {
			return false
		}
		p += step
	}
	return true
}

// A chunkWant says which chunks a read may skip: those whose filter says they don't hold Trace (a trace id, for span
// streams), or don't hold, for one of Tokens' line filters, all the keys of any of its alternatives (lineTokens).
type chunkWant struct {
	Trace  string
	Tokens [][][]uint64
}

// may says whether a chunk with this filter may hold what's wanted.
func (w chunkWant) may(filter []byte) bool {
	if w.Trace != "" && !filterHas(filter, w.Trace) {
		return false
	}
	for _, alts := range w.Tokens {
		if !slices.ContainsFunc(alts, func(keys []uint64) bool {
			return !slices.ContainsFunc(keys, func(h uint64) bool { return !tokenFilterHas(filter, h) })
		}) {
			return false
		}
	}
	return true
}

// lineTokens is chunkWant's Tokens for a pipeline: for each of its leading |=, |~ and |> filters, its values'
// alternatives, each the keys every line it matches holds. A filter with a value that may match a line without any is
// left out.
func lineTokens(stages []lqStage) [][][]uint64 {
	var out [][][]uint64
	for _, st := range stages[:leadingFilters(stages)] {
		f := st.(*lqLineFilter)
		ok := f.Op == "|=" || f.Op == "|~" || f.Op == "|>"
		var alts [][]uint64
		for i, v := range f.Values {
			var vs [][]uint64
			if f.Op == "|=" {
				vs = [][]uint64{literalKeys(v)}
			} else if ok && f.Res[i] != nil {
				vs = regexpKeys(f.Res[i])
			}
			ok = ok && len(vs) > 0 && !slices.ContainsFunc(vs, func(a []uint64) bool { return len(a) == 0 })
			alts = append(alts, vs...)
		}
		if ok {
			out = append(out, alts)
		}
	}
	return out
}

// Marks in what a match is made of (seqKeys): runes not known, or the text's or a line's start or end.
const (
	runeAny   = -1
	runeBegin = -2
	runeEnd   = -3
)

// seqKeys is the keys a line holds where text made of seq is: of each run of token runes, its picked n-grams if it's
// long, its hash if it's short with a rune that isn't a token's, or a start (on its left) or an end (on its right), on
// each side.
func seqKeys(seq []rune) []uint64 {
	var tz tokenizer
	var out []uint64
	add := func(h uint64) { out = append(out, h) }
	for i := 0; i < len(seq); {
		if seq[i] < 0 || !tokenRune(seq[i]) {
			i++
			continue
		}
		j := i
		var run []rune
		for ; j < len(seq) && seq[j] >= 0 && tokenRune(seq[j]); j++ {
			run = append(run, foldRune(seq[j]))
		}
		if j-i >= longToken || i > 0 && (seq[i-1] >= 0 || seq[i-1] == runeBegin) && j < len(seq) && (seq[j] >= 0 || seq[j] == runeEnd) {
			tz.keys(run, add)
		}
		i = j
	}
	return out
}

// literalKeys is the keys a line holds where it holds s.
func literalKeys(s string) []uint64 {
	if !utf8.ValidString(s) {
		return nil
	}
	seq := append([]rune{runeAny}, []rune(s)...)
	return seqKeys(append(seq, runeAny))
}

// regexpKeys is the keys a line holds where re matches it: one list for each alternative of an alternation at the
// top, else one.
func regexpKeys(re *regexp.Regexp) [][]uint64 {
	t, err := syntax.Parse(re.String(), syntax.Perl) // as regexp.Compile parses it
	if err != nil {
		return nil
	}
	for t.Op == syntax.OpCapture {
		t = t.Sub[0]
	}
	alts := []*syntax.Regexp{t}
	if t.Op == syntax.OpAlternate {
		alts = t.Sub
	}
	var out [][]uint64
	for _, a := range alts {
		out = append(out, seqKeys(append(regexpRunes(a, []rune{runeAny}), runeAny))) // matched anywhere in the line
	}
	return out
}

// regexpRunes adds what a match of re is made of to seq: its literal runes (their case doesn't matter, as keys are
// folded), starts and ends, and runeAny for anything else.
func regexpRunes(re *syntax.Regexp, seq []rune) []rune {
	switch re.Op {
	case syntax.OpLiteral:
		return append(seq, re.Rune...)
	case syntax.OpCapture:
		return regexpRunes(re.Sub[0], seq)
	case syntax.OpConcat:
		for _, sub := range re.Sub {
			seq = regexpRunes(sub, seq)
		}
		return seq
	case syntax.OpBeginLine, syntax.OpBeginText:
		return append(seq, runeBegin)
	case syntax.OpEndLine, syntax.OpEndText:
		return append(seq, runeEnd)
	case syntax.OpEmptyMatch, syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return seq // they match no runes
	}
	return append(seq, runeAny)
}
