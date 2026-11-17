package unidash

import (
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// lineKeys is every key tokenFilter keeps of a line.
func lineKeys(line string) []uint64 {
	var tz tokenizer
	var out []uint64
	tz.line(line, func(h uint64) { out = append(out, h) })
	return out
}

func tokenKey(t string) uint64 {
	var rs []rune
	for _, r := range t {
		rs = append(rs, foldRune(r))
	}
	return runesHash(tokenHashStart, rs)
}

func TestLiteralKeys(t *testing.T) {
	keys := func(ts ...string) []uint64 {
		var out []uint64
		for _, s := range ts {
			out = append(out, tokenKey(s))
		}
		return out
	}
	long := "c0ffee00deadbeef51d3" // longToken runes or more: kept as picked n-grams
	for lit, want := range map[string][]uint64{
		"abc-12":              nil,               // both may be parts of longer tokens: "xabc-123"
		" abc-12 ":            keys("abc", "12"), // both whole
		"x abc":               keys(),            // "x" and "abc" touch the edges
		"a b c":               keys("b"),         // only b has something else on each side
		"Error: Timeout ":     keys("timeout"),   // case doesn't matter
		"ſtatus=200 ":         keys("200"),       // ſ folds with s, but touches the edge
		" ſtatus=":            keys("STATUS"),    // whole, folded: the same as status
		"":                    nil,
		"-- ":                 nil,
		"a\xffb c ":           nil,            // not valid UTF-8: nothing
		" Kelvin ":            keys("kelvin"), // the Kelvin sign is a K
		" straße ":            keys("straße"),
		" yͅx ":               keys("yͅx"), // ͅ folds with ι, so it's a token rune though not a letter
		" 12 :":               keys("12"),  // a no-break space is no token rune
		"été ":                nil,
		" étÉ ":               keys("ÉTÉ"),
		" " + long[:14]:       nil, // short, and touches an edge
		"x" + long[:13] + " ": nil,
		"x" + long[:14] + " ": literalKeys(long[:14] + "x"), // long: its n-grams, wherever it is
	} {
		got := literalKeys(lit)
		if !slices.Equal(got, want) {
			t.Errorf("literalKeys(%q) = %x, want %x", lit, got, want)
		}
	}
	// A long piece checks its picked n-grams, which every token holding it keeps.
	piece := literalKeys(long)
	if len(piece) == 0 {
		t.Fatal("a long literal has no keys")
	}
	for _, line := range []string{long, "x" + long + "y", "id=FF" + strings.ToUpper(long) + "00 done"} {
		for _, k := range piece {
			if !slices.Contains(lineKeys(line), k) {
				t.Errorf("%q: key %x of %q isn't kept", line, k, long)
			}
		}
	}
}

func TestRegexpKeys(t *testing.T) {
	for re, want := range map[string][][]string{
		`error`:                     {nil},
		` error `:                   {{"error"}},
		`(?i) ERROR `:               {{"error"}},
		`^error `:                   {{"error"}},
		`(?m) error$`:               {{"error"}},
		`\berror\b`:                 {nil},
		`time(out)? .*retry`:        {nil},
		` (timeout|refused) `:       {nil},
		`( timeout |x refused )`:    {{"timeout"}, {"refused"}},
		`x [0-9]+ y `:               {{"y"}},
		`^(?:GET|POST) /api/users `: {{"api", "users"}},
	} {
		got := regexpKeys(regexp.MustCompile(re))
		if len(got) != len(want) {
			t.Errorf("regexpKeys(%q): %d alternatives, want %d", re, len(got), len(want))
			continue
		}
		for i, ts := range want {
			var w []uint64
			for _, s := range ts {
				w = append(w, tokenKey(s))
			}
			if !slices.Equal(got[i], w) {
				t.Errorf("regexpKeys(%q)[%d] = %x, want %x", re, i, got[i], w)
			}
		}
	}
}

// filterMisses says what's wrong if the filter of a chunk holding line says it can't hold what line filter f passes.
func filterMisses(line string, f *lqLineFilter) string {
	if !compileLineFilter(f)(&lineCtx{line: line}) {
		return ""
	}
	if !(chunkWant{Tokens: lineTokens([]lqStage{f})}).may(tokenFilter([]logEntry{{line: line}})) {
		return "the filter misses a line " + f.Op + " " + strings.Join(f.Values, " or ") + " passes"
	}
	return ""
}

// lineFilterOf is a line filter as the parser makes it, without the parser's quoting.
func lineFilterOf(op string, values ...string) *lqLineFilter {
	f := &lqLineFilter{Op: op, Values: values}
	if op[1] == '~' {
		for _, v := range values {
			re, err := regexp.Compile(v)
			if err != nil {
				return nil
			}
			f.Res = append(f.Res, re)
		}
	}
	return f
}

// swapCase changes the case of some of s's letters, as (?i) lets them be.
func swapCase(r *rand.Rand, s string) string {
	var b strings.Builder
	for _, c := range s {
		if r.IntN(2) == 0 {
			c = unicode.SimpleFold(c)
		}
		b.WriteRune(c)
	}
	return b.String()
}

// pieceFilters are line filters a line holding piece (at its start or end, with atStart or atEnd) passes.
func pieceFilters(r *rand.Rand, piece string, atStart, atEnd bool) []*lqLineFilter {
	q := regexp.QuoteMeta(piece)
	out := []*lqLineFilter{lineFilterOf("|=", piece), lineFilterOf("|=", "zzz", piece)}
	if utf8.ValidString(piece) {
		out = append(out, lineFilterOf("|~", q), lineFilterOf("|~", "(?i)"+regexp.QuoteMeta(swapCase(r, piece))), lineFilterOf("|~", "zzz|"+q))
		if atStart {
			out = append(out, lineFilterOf("|~", "^"+q))
		}
		if atEnd {
			out = append(out, lineFilterOf("|~", q+"$"))
		}
		if n := utf8.RuneCountInString(piece); n > 2 { // a wildcard in its middle
			rs := []rune(piece)
			k := 1 + r.IntN(n-2)
			out = append(out, lineFilterOf("|~", regexp.QuoteMeta(string(rs[:k]))+".*"+regexp.QuoteMeta(string(rs[k+1:]))))
		}
	}
	return slices.DeleteFunc(out, func(f *lqLineFilter) bool { return f == nil })
}

// randText is a line of words, ids, punctuation, runes of other cases and the odd invalid byte.
func randText(r *rand.Rand) string {
	parts := []string{"error", "Timeout", "abc-123", "user_id=", "c0ffee00deadbeef51d3c0ffee", "Kelvin", "ſtatus", "STATUS",
		"straße", "yͅx", "\xff", "é", "-", " ", "  ", "=", "/", " ", "日本語", "12", "x"}
	var b strings.Builder
	for range 1 + r.IntN(12) {
		if r.IntN(4) == 0 {
			b.WriteString(randHex(1 + r.IntN(40)))
		} else {
			b.WriteString(parts[r.IntN(len(parts))])
		}
	}
	return b.String()
}

// A line's keys are what its runs of token runes give rune by rune (seqKeys, bounded by the line's ends), whether the
// tokenizer took them as ASCII or as runes; Kelvin, ſ and straße mix ASCII with other runes in one token.
func TestTokenizerASCII(t *testing.T) {
	r := rand.New(rand.NewPCG(9, 10))
	for i := range 20000 {
		line := randText(r)
		if i%4 == 0 {
			line = genLine(r, "svc", "info")
		}
		want := seqKeys(append(append([]rune{runeBegin}, []rune(line)...), runeEnd))
		if got := lineKeys(line); !slices.Equal(got, want) {
			t.Fatalf("%q: keys %x, want %x", line, got, want)
		}
	}
}

// winnow picks what the smallest of each run picked, ties and repeats too.
func TestWinnow(t *testing.T) {
	r := rand.New(rand.NewPCG(11, 12))
	var tz tokenizer
	for range 5000 {
		tz.grams = tz.grams[:0]
		for range r.IntN(40) {
			tz.grams = append(tz.grams, uint64(r.IntN(6)))
		}
		var got, want []uint64
		tz.winnow(func(h uint64) { got = append(got, h) })
		for i := 0; i+gramWindow <= len(tz.grams); i++ {
			if m := slices.Min(tz.grams[i : i+gramWindow]); i == 0 || m != want[len(want)-1] {
				want = append(want, m)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%v: picked %v, want %v", tz.grams, got, want)
		}
	}
}

// TestTokenFilterNoMisses holds the filter to every line filter a line passes, for pieces of random lines cut at any
// byte, as literals and as regexps.
func TestTokenFilterNoMisses(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(7, 8))
	for range 20000 {
		line := randText(r)
		i := r.IntN(len(line) + 1)
		j := i + r.IntN(len(line)-i+1)
		for _, f := range pieceFilters(r, line[i:j], i == 0, j == len(line)) {
			if why := filterMisses(line, f); why != "" {
				t.Fatalf("%q: %s", line, why)
			}
		}
	}
}

func FuzzTokenFilter(f *testing.F) {
	f.Add("request c0ffee00deadbeef51d3c0ffee00feed done", 8, 40, uint8(0))
	f.Add("xKelvin ſtatus=200", 0, 12, uint8(1))
	f.Add("a\xc3\xa9b-12 c", 1, 7, uint8(2))
	f.Add("abc-123", 0, 6, uint8(0))
	f.Fuzz(func(t *testing.T, line string, i, j int, seed uint8) {
		if i < 0 || j < i || j > len(line) {
			return
		}
		r := rand.New(rand.NewPCG(uint64(seed), 1))
		for _, fl := range pieceFilters(r, line[i:j], i == 0, j == len(line)) {
			if why := filterMisses(line, fl); why != "" {
				t.Fatalf("%q: %s", line, why)
			}
		}
	})
}

// TestTokenFilterSkips checks the filter does its job: a chunk without the id is skipped, one with it isn't.
func TestTokenFilterSkips(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 1))
	var es []logEntry
	for range 2000 {
		es = append(es, logEntry{line: genLine(r, "svc", "info")})
	}
	f, raw := tokenFilter(es), 0
	for _, e := range es {
		raw += len(e.line)
	}
	if f[0]&tokenFilterMark == 0 || len(f)-1 > raw/100+8 { // at most 1% of the lines' bytes
		t.Fatalf("filter of %d bytes for %d of lines, mark %x", len(f), raw, f[0])
	}
	if filterHas(f, randHex(32)) != true {
		t.Error("a token filter says something of trace ids")
	}
	skipped := 0
	for range 1000 {
		if !(chunkWant{Tokens: lineTokens([]lqStage{lineFilterOf("|=", randHex(32))})}).may(f) {
			skipped++
		}
	}
	if skipped < 900 { // at 1%, a small chunk like this reads about 5% of searches for an id it lacks
		t.Errorf("skipped %d of 1000 chunks without the id", skipped)
	}
	want := chunkWant{Tokens: lineTokens([]lqStage{lineFilterOf("|=", genNeedle)})}
	if !want.may(tokenFilter(append(es, logEntry{line: "found " + genNeedle + " here"}))) {
		t.Error("the chunk with the id is skipped")
	}
	if !(chunkWant{Tokens: want.Tokens}).may(nil) || !want.may(traceFilter(map[string]bool{"x": true})) {
		t.Error("a chunk without a token filter is skipped")
	}
}
