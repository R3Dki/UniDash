package unidash

import (
	"cmp"
	"encoding/json"
	"math/bits"
	"slices"
	"strings"
)

// Log patterns and detected fields, for Explore. Both run on a sample of lines a query returned
// (up to ~10,000), so they're single passes that allocate little.

// ---- patterns: similar lines grouped into templates, like Loki's pattern ingester (Drain)

// logPattern is a group of similar lines. Pattern is their text with what varies replaced by <_>,
// usable as a pattern filter (|> "...") that matches each of them.
type logPattern struct {
	Pattern string `json:"pattern"`
	Count   int    `json:"count"`
	Sample  string `json:"sample"` // the first of the lines
	Lines   []int  `json:"-"`      // indexes into lines, ascending, to chart the pattern over time
}

const (
	patParam    = "\x00" // what varies, while clustering: one byte no literal can match into; <_> in patterns
	patMaxLine  = 2048   // longer lines are cut at a space and end in <_>
	patDepth    = 2      // the tree routes on token count, then on this many first tokens (Drain's depth 4)
	patSim      = 0.4    // a line joins the most similar cluster if at least this share of tokens fit
	patMaxKids  = 100    // per tree node; tokens past that share the <_> child
	patLeafMost = 64     // clusters compared per leaf, most recently used first
)

type patNode struct {
	kids     map[string]*patNode
	clusters []int // at the leaves, most recently used first
}

type patCluster struct {
	tokens []string // the template
	seps   []string // the whitespace before each token, or <_> where it differs between lines
	count  int
	first  int // line
}

type patDrain struct {
	root     map[int]*patNode // by token count
	clusters []patCluster
	buf      []byte
	ends     []int
	toks     []string // the current line's tokens, masked
	gaps     []string // and the whitespace before each
}

// logPatterns groups lines into at most max patterns (all if max <= 0), most lines first.
func logPatterns(lines []string, max int) []logPattern {
	d := patDrain{root: map[int]*patNode{}}
	of := make([]int32, len(lines)) // each line's cluster
	total := 0
	for li, line := range lines {
		of[li] = -1
		if d.tokenize(line); len(d.toks) == 0 {
			continue
		}
		total++
		leaf, at := d.match()
		if at < 0 {
			of[li] = int32(d.add(li))
			continue
		}
		ci := leaf.clusters[at]
		copy(leaf.clusters[1:at+1], leaf.clusters[:at])
		leaf.clusters[0] = ci
		d.merge(ci)
		of[li] = int32(ci)
	}

	// Clusters can end up with the same pattern (a different number of tokens varied), so merge.
	var out []logPattern
	index := make(map[string]int, len(d.clusters))
	group := make([]int, len(d.clusters))
	for ci := range d.clusters {
		c := &d.clusters[ci]
		p := patString(c.tokens, c.seps)
		g, ok := index[p]
		if !ok {
			g = len(out)
			index[p] = g
			out = append(out, logPattern{Pattern: p, Sample: lines[c.first]})
		}
		out[g].Count += c.count
		group[ci] = g
	}
	all, off := make([]int, total), 0
	for g := range out {
		out[g].Lines = all[off : off : off+out[g].Count]
		off += out[g].Count
	}
	for li, ci := range of {
		if ci >= 0 {
			g := &out[group[ci]]
			g.Lines = append(g.Lines, li)
		}
	}
	slices.SortStableFunc(out, func(a, b logPattern) int { return cmp.Compare(b.Count, a.Count) })
	if max > 0 && len(out) > max {
		out = out[:max]
	}
	return out
}

// tokenize splits line at whitespace into d.toks, with variables masked, and d.gaps.
func (d *patDrain) tokenize(line string) {
	d.buf, d.ends, d.gaps, d.toks = d.buf[:0], d.ends[:0], d.gaps[:0], d.toks[:0]
	cut := len(line) > patMaxLine
	if cut {
		line = line[:strings.LastIndexAny(line[:patMaxLine], " \t")+1]
	}
	for i := 0; ; {
		j := i
		for j < len(line) && patSpace(line[j]) {
			j++
		}
		if j == len(line) {
			if cut {
				d.word(line[i:j], patParam)
			}
			break
		}
		k := j
		for k < len(line) && !patSpace(line[k]) {
			k++
		}
		d.word(line[i:j], line[j:k])
		i = k
	}
	if len(d.ends) == 0 {
		return
	}
	s, start := string(d.buf), 0 // one string per line; tokens are slices of it
	for _, end := range d.ends {
		d.toks = append(d.toks, s[start:end])
		start = end
	}
}

func (d *patDrain) word(gap, w string) {
	d.buf = patMask(d.buf, w)
	d.ends = append(d.ends, len(d.buf))
	d.gaps = append(d.gaps, gap)
}

// match finds the leaf for the current line, and the index there of the most similar cluster,
// or -1 if none is similar enough.
func (d *patDrain) match() (*patNode, int) {
	node := d.root[len(d.toks)]
	for i := 0; node != nil && i < patDepth && i < len(d.toks); i++ {
		next := node.kids[patKey(d.toks[i])]
		if next == nil {
			next = node.kids[patParam]
		}
		node = next
	}
	if node == nil {
		return nil, -1
	}
	best, bestSame, bestParams := -1, -1, -1
	for at, ci := range node.clusters {
		same, params := 0, 0
		for i, t := range d.clusters[ci].tokens {
			if t == patParam {
				params++ // as in Drain, a whole-token <_> doesn't make lines similar
			}
			if t == d.toks[i] || t != patParam && patFits(t, d.toks[i]) {
				same++
			}
		}
		if same > bestSame || same == bestSame && params > bestParams {
			best, bestSame, bestParams = at, same, params
		}
	}
	if best < 0 || float64(bestSame) < patSim*float64(len(d.toks)) {
		return node, -1
	}
	return node, best
}

// merge widens cluster ci's template to cover the current line.
func (d *patDrain) merge(ci int) {
	c := &d.clusters[ci]
	c.count++
	for i, t := range c.tokens {
		if u := d.toks[i]; t != u && t != patParam && !patFits(t, u) {
			c.tokens[i] = patMerge(t, u)
		}
	}
	for i, s := range c.seps {
		if s != patParam && s != d.gaps[i] {
			c.seps[i] = patParam
		}
	}
}

// add makes the current line a new cluster, and files it in the tree.
func (d *patDrain) add(li int) int {
	ci := len(d.clusters)
	d.clusters = append(d.clusters, patCluster{tokens: slices.Clone(d.toks), seps: slices.Clone(d.gaps), count: 1, first: li})
	node := d.root[len(d.toks)]
	if node == nil {
		node = &patNode{}
		d.root[len(d.toks)] = node
	}
	for i := 0; i < patDepth && i < len(d.toks); i++ {
		k := patKey(d.toks[i])
		next := node.kids[k]
		if next == nil && k != patParam && len(node.kids) >= patMaxKids-1 {
			k, next = patParam, node.kids[patParam]
		}
		if next == nil {
			if node.kids == nil {
				node.kids = map[string]*patNode{}
			}
			next = &patNode{}
			node.kids[k] = next
		}
		node = next
	}
	node.clusters = slices.Insert(node.clusters, 0, ci)
	if len(node.clusters) > patLeafMost {
		node.clusters = node.clusters[:patLeafMost]
	}
	return ci
}

// patKey is the tree key of a token: tokens with variables share one, so they don't fan out the tree.
// (A NUL in a line reads as a variable too, which a <_> matches.)
func patKey(t string) string {
	if strings.Contains(t, patParam) {
		return patParam
	}
	return t
}

// patFits reports whether token u fits template token t, whose <_>s stand for any text. Each
// literal is matched at its leftmost place, as Loki's pattern matcher does.
func patFits(t, u string) bool {
	k := strings.Index(t, patParam)
	if k < 0 {
		return t == u
	}
	if !strings.HasPrefix(u, t[:k]) {
		return false
	}
	u, t = u[k:], t[k+len(patParam):]
	for {
		k = strings.Index(t, patParam)
		if k < 0 {
			return strings.HasSuffix(u, t)
		}
		i := strings.Index(u, t[:k])
		if i < 0 {
			return false
		}
		u, t = u[i+k:], t[k+len(patParam):]
	}
}

// patMerge widens token t to also cover u, keeping what they share before and after punctuation:
// "path=/a" and "path=/b" make "path=/<_>", "web-1" and "web-2" "web-<_>".
func patMerge(t, u string) string {
	p := 0
	for p < len(t) && p < len(u) && t[p] == u[p] {
		p++
	}
	for p > 0 && !patBoundary(t[p-1]) {
		p--
	}
	s, most := 0, min(len(t), len(u))-p
	for s < most && t[len(t)-1-s] == u[len(u)-1-s] {
		s++
	}
	for s > 0 && !patBoundary(t[len(t)-s]) {
		s--
	}
	if p == 0 && s == 0 {
		return patParam
	}
	return t[:p] + patParam + t[len(t)-s:]
}

// patBoundary: punctuation a merged token may keep up to.
func patBoundary(c byte) bool {
	return strings.IndexByte("!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~", c) >= 0
}

// patString is the pattern a template makes, with consecutive <_>s collapsed into one.
func patString(tokens, seps []string) string {
	b := make([]byte, 0, 64)
	end := -1 // len(b) right after the last <_>
	for i, t := range tokens {
		if seps[i] == patParam {
			if end != len(b) {
				b = append(b, patParam...)
				end = len(b)
			}
		} else {
			b = append(b, seps[i]...)
		}
		if strings.HasPrefix(t, patParam) && end >= 0 && strings.TrimSpace(string(b[end:])) == "" {
			b, t = b[:end], t[len(patParam):] // "<_> <_>" is "<_>"
		}
		b = append(b, t...)
		if strings.HasSuffix(t, patParam) {
			end = len(b)
		}
	}
	p := strings.ReplaceAll(string(b), patParam, "<_>")
	for strings.Contains(p, "<_><_>") { // a line had "<_>" in it, next to a variable
		p = strings.ReplaceAll(p, "<_><_>", "<_>")
	}
	return p
}

func patSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f'
}

// patMask appends token w to buf with its variables replaced by patParam. The token is split at
// punctuation that can't be inside a variable, so "id=42," is "id=<_>," and "/users/42" "/users/<_>".
func patMask(buf []byte, w string) []byte {
	start := 0
	for i := 0; i < len(w); i++ {
		if w[i] == ',' && i > 0 && i+1 < len(w) && patDigit(w[i-1]) && patDigit(w[i+1]) {
			continue // 1,234 and 10:00:00,123 stay whole
		}
		switch w[i] {
		case '=', '/', '(', ')', '[', ']', '{', '}', ',', ';', '"', '\'', '<', '>', '?', '&', '|', '#', '@':
			buf = patMaskPart(buf, w[start:i])
			buf = append(buf, w[i])
			start = i + 1
		}
	}
	return patMaskPart(buf, w[start:])
}

func patMaskPart(buf []byte, s string) []byte {
	core := strings.TrimRight(s, ".:") // the end of a sentence, or "port 22:"
	if patVar(core) {
		return append(append(buf, patParam...), s[len(core):]...)
	}
	if k := strings.IndexByte(core, ':'); k >= 0 && patVar(core[k+1:]) { // pid:1234, main.go:42
		return append(append(append(buf, s[:k+1]...), patParam...), s[len(core):]...)
	}
	return append(buf, s...)
}

// patVar reports whether s is obviously a variable: a number, date, time, IP address, duration,
// size, hex id (0x…, or 8+ hex digits with a digit among them, like UUIDs and MACs) or IPv6 address.
func patVar(s string) bool {
	if s == "" {
		return false
	}
	i := 0
	if (s[0] == '-' || s[0] == '+') && len(s) > 1 {
		i = 1
	}
	if patDigit(s[i]) && (patNumeric(s) || patUnits(s[i:])) {
		return true
	}
	return patHex(s) || patIPv6(s)
}

func patDigit(c byte) bool { return c >= '0' && c <= '9' }

func patHexDigit(c byte) bool { return patDigit(c) || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }

// patNumeric: numbers, versions, IPv4 (with port), dates and times like 2026-11-14T10:00:00.123+02:00.
func patNumeric(s string) bool {
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case patDigit(c), c == '.', c == ':', c == '-', c == '+', c == ',', c == '_':
		case c == 'T':
			if i == 0 || i == len(s)-1 || !patDigit(s[i-1]) || !patDigit(s[i+1]) {
				return false
			}
		case c == 'Z' && i == len(s)-1:
		default:
			return false
		}
	}
	return true
}

var patUnitNames = []string{"ns", "us", "µs", "μs", "ms", "s", "m", "h", "d", "w", "%",
	"b", "k", "kb", "kib", "mb", "mib", "gb", "gib", "tb", "tib", "pb", "pib"}

// patUnits: numbers with units, like 12ms, 1h2m3s, 20KB, 1.2MiB, 50%.
func patUnits(s string) bool {
	for s != "" {
		i := 0
		for i < len(s) && (patDigit(s[i]) || s[i] == '.') {
			i++
		}
		j := i
		for j < len(s) && !patDigit(s[j]) && s[j] != '.' {
			j++
		}
		if i == 0 || !slices.ContainsFunc(patUnitNames, func(u string) bool { return strings.EqualFold(s[i:j], u) }) {
			return false
		}
		s = s[j:]
	}
	return true
}

func patHex(s string) bool {
	if len(s) > 2 && s[0] == '0' && (s[1] == 'x' || s[1] == 'X') {
		s = s[2:]
		return !strings.ContainsFunc(s, func(r rune) bool { return r > 0x7f || !patHexDigit(byte(r)) })
	}
	n, digit := 0, false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case patDigit(c):
			n++
			digit = true
		case patHexDigit(c):
			n++
		case c != '-' && c != ':':
			return false
		}
	}
	return n >= 8 && digit
}

func patIPv6(s string) bool {
	colons, n := 0, 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == ':':
			colons++
		case patHexDigit(c):
			n++
		case c != '.': // ::ffff:10.0.0.1
			return false
		}
	}
	return colons >= 2 && n > 0
}

// ---- detected fields: the keys lines and their fields have, like Grafana's detected fields

// detectedField is a key seen in lines (as JSON or logfmt) or in their fields.
type detectedField struct {
	Name        string   `json:"name"`             // sanitized like Loki's parsers: a.b → a_b, nested JSON a → b: a_b
	Type        string   `json:"type"`             // "string", "int", "float", "bool", "duration" or "bytes"
	Count       int      `json:"count"`            // lines that have it
	Parser      string   `json:"parser"`           // "fields", "json" or "logfmt": the first of those that saw it
	Values      []string `json:"values,omitempty"` // up to 5 most common values, if it has few
	Cardinality int      `json:"cardinality"`      // distinct values, counting stops at dfMaxDistinct
}

const (
	dfMaxDistinct = 1000
	dfLowCard     = 50 // fields with at most this many distinct values list their most common ones
	dfTopValues   = 5
)

// parsers, in order of preference for detectedField.Parser
const (
	dfFields = 1 << iota
	dfJSON
	dfLogfmt
)

var dfParsers = [...]string{"fields", "json", "logfmt"}

// types a value can be
const (
	dfInt = 1 << iota
	dfFloat
	dfBool
	dfDuration
	dfBytes
	dfAny = dfInt | dfFloat | dfBool | dfDuration | dfBytes
)

type dfValue struct {
	v string
	n int
}

type dfField struct {
	detectedField
	kinds, parsers uint8
	typed          bool // a value was seen (empty ones don't count)
	last           int  // line last counted
	index          map[string]int32
	vals           []dfValue
}

type dfPair struct {
	a, b int // key in dfDetector.keys
	val  string
}

type dfDetector struct {
	byName map[string]*dfField
	list   []*dfField
	key    []byte // the key being read
	keys   []byte // the line's keys, end to end
	pairs  []dfPair
}

// detectFields lists the keys in lines and fields (fields[i] is lines[i]'s fields as a JSON
// object, or empty), most common first.
func detectFields(lines []string, fields [][]byte) []detectedField {
	d := dfDetector{byName: map[string]*dfField{}}
	for i, line := range lines {
		if i < len(fields) && len(fields[i]) > 0 {
			if d.reset(); d.json(string(fields[i])) {
				d.commit(i, dfFields)
			}
		}
		if t := strings.TrimSpace(line); strings.HasPrefix(t, "{") {
			if d.reset(); d.json(t) {
				d.commit(i, dfJSON)
				continue
			}
		}
		if d.reset(); d.logfmt(line) {
			d.commit(i, dfLogfmt)
		}
	}

	out := make([]detectedField, len(d.list))
	for i, f := range d.list {
		r := f.detectedField
		r.Type = dfType(f.kinds, f.typed)
		r.Parser = dfParsers[bits.TrailingZeros8(f.parsers)]
		r.Cardinality = len(f.vals)
		if r.Cardinality <= dfLowCard {
			slices.SortFunc(f.vals, func(a, b dfValue) int { return cmp.Or(cmp.Compare(b.n, a.n), strings.Compare(a.v, b.v)) })
			for _, v := range f.vals[:min(len(f.vals), dfTopValues)] {
				r.Values = append(r.Values, v.v)
			}
		}
		out[i] = r
	}
	slices.SortFunc(out, func(a, b detectedField) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), strings.Compare(a.Name, b.Name))
	})
	return out
}

func (d *dfDetector) reset() { d.key, d.keys, d.pairs = d.key[:0], d.keys[:0], d.pairs[:0] }

func (d *dfDetector) pair(v string) {
	a := len(d.keys)
	d.keys = append(d.keys, d.key...)
	d.pairs = append(d.pairs, dfPair{a, len(d.keys), v})
}

// commit counts the pairs read from line i; a line counts once per key.
func (d *dfDetector) commit(line int, parser uint8) {
	for _, p := range d.pairs {
		name := d.keys[p.a:p.b]
		if len(name) == 0 {
			continue
		}
		f := d.byName[string(name)]
		if f == nil {
			f = &dfField{detectedField: detectedField{Name: string(name)}, kinds: dfAny, last: -1}
			d.byName[f.Name] = f
			d.list = append(d.list, f)
		}
		f.parsers |= parser
		if f.last == line {
			continue
		}
		f.last = line
		f.Count++
		if p.val != "" && f.kinds != 0 {
			f.typed = true
			f.kinds &= dfKinds(p.val)
		}
		if k, ok := f.index[p.val]; ok {
			f.vals[k].n++
		} else if len(f.vals) < dfMaxDistinct {
			if f.index == nil {
				f.index = map[string]int32{}
			}
			f.index[p.val] = int32(len(f.vals))
			f.vals = append(f.vals, dfValue{p.val, 1})
		}
	}
}

// json reads s as a JSON object: scalars become pairs, nested objects are flattened (a_b) and
// arrays skipped, as Loki's json parser does. False if it isn't one.
func (d *dfDetector) json(s string) bool {
	i := dfSkipSpace(s, 0)
	if i >= len(s) || s[i] != '{' {
		return false
	}
	i = d.object(s, i, 0)
	return i >= 0 && dfSkipSpace(s, i) == len(s)
}

// object reads the object at s[i] and returns where it ends, or -1.
func (d *dfDetector) object(s string, i, depth int) int {
	prefix := len(d.key)
	i = dfSkipSpace(s, i+1)
	if i < len(s) && s[i] == '}' {
		return i + 1
	}
	for i < len(s) && s[i] == '"' {
		end := dfString(s, i)
		if end < 0 {
			return -1
		}
		d.key = dfSanitize(d.key[:prefix], strings.TrimSpace(dfUnquote(s[i:end])), prefix == 0)
		if i = dfSkipSpace(s, end); i >= len(s) || s[i] != ':' {
			return -1
		}
		if i = dfSkipSpace(s, i+1); i >= len(s) {
			return -1
		}
		switch s[i] {
		case '{':
			if depth >= 32 {
				return -1
			}
			i = d.object(s, i, depth+1)
		case '[':
			i = dfSkip(s, i)
		case '"':
			end := dfString(s, i)
			if end > 0 {
				d.pair(dfUnquote(s[i:end]))
			}
			i = end
		default:
			j := i
			for j < len(s) && strings.IndexByte(",}] \t\r\n", s[j]) < 0 {
				j++
			}
			if v := s[i:j]; v != "null" {
				d.pair(v)
			}
			i = j
		}
		if i < 0 {
			return -1
		}
		d.key = d.key[:prefix]
		if i = dfSkipSpace(s, i); i < len(s) && s[i] == '}' {
			return i + 1
		}
		if i >= len(s) || s[i] != ',' {
			return -1
		}
		i = dfSkipSpace(s, i+1)
	}
	return -1
}

// logfmt reads the k=v and k="v w" pairs in s, skipping other words. False if it has none.
func (d *dfDetector) logfmt(s string) bool {
	for i := 0; i < len(s); {
		for i < len(s) && s[i] <= ' ' {
			i++
		}
		start := i
		for i < len(s) && (s[i] == '_' || s[i]|0x20 >= 'a' && s[i]|0x20 <= 'z' ||
			i > start && (patDigit(s[i]) || s[i] == '.' || s[i] == '-')) {
			i++
		}
		if i > start && i < len(s) && s[i] == '=' {
			key := s[start:i]
			var v string
			if i++; i < len(s) && s[i] == '"' {
				if end := dfString(s, i); end < 0 {
					v, i = s[i+1:], len(s)
				} else {
					v, i = dfUnquote(s[i:end]), end
				}
			} else {
				j := i
				for j < len(s) && s[j] > ' ' {
					j++
				}
				v, i = s[i:j], j
			}
			d.key = dfSanitize(d.key[:0], key, true)
			d.pair(v)
			continue
		}
		for i < len(s) && s[i] > ' ' { // not a pair: skip the word, quoted parts and all
			if s[i] != '"' {
				i++
			} else if i = dfString(s, i); i < 0 {
				return len(d.pairs) > 0
			}
		}
	}
	return len(d.pairs) > 0
}

// dfSanitize appends name to key the way Loki makes label names: characters other than
// [a-zA-Z0-9_] become _, nested names are joined with _, and a leading digit gets a _ before it.
func dfSanitize(key []byte, name string, first bool) []byte {
	if !first {
		key = append(key, '_')
	} else if name != "" && patDigit(name[0]) {
		key = append(key, '_')
	}
	for i := 0; i < len(name); i++ {
		switch c := name[i]; {
		case c == '_', patDigit(c), c|0x20 >= 'a' && c|0x20 <= 'z':
			key = append(key, c)
		case c < 0x80 || c >= 0xc0: // one _ per character, not per byte
			key = append(key, '_')
		}
	}
	return key
}

func dfSkipSpace(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
		i++
	}
	return i
}

// dfString returns where the quoted string at s[i] ends, or -1.
func dfString(s string, i int) int {
	for j := i + 1; j < len(s); j++ {
		switch s[j] {
		case '\\':
			j++
		case '"':
			return j + 1
		}
	}
	return -1
}

// dfUnquote is the text of a quoted string, unescaped if it needs to be.
func dfUnquote(q string) string {
	if !strings.Contains(q, `\`) {
		return q[1 : len(q)-1]
	}
	var s string
	if json.Unmarshal([]byte(q), &s) != nil {
		return q[1 : len(q)-1]
	}
	return s
}

// dfSkip returns where the array or object at s[i] ends, or -1.
func dfSkip(s string, i int) int {
	depth := 0
	for ; i < len(s); i++ {
		switch s[i] {
		case '"':
			if i = dfString(s, i) - 1; i < 0 {
				return -1
			}
		case '[', '{':
			depth++
		case ']', '}':
			if depth--; depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}

// dfKinds is the set of types value v (not empty) satisfies.
func dfKinds(v string) uint8 {
	switch v {
	case "true", "false", "True", "False", "TRUE", "FALSE":
		return dfBool
	}
	s := v
	if s[0] == '-' || s[0] == '+' {
		s = s[1:]
	}
	n := dfNumber(s)
	switch {
	case n == 0:
		return 0
	case n == len(s) && strings.ContainsAny(s, ".eE"):
		return dfFloat
	case n == len(s):
		return dfInt | dfFloat
	case dfDurationOK(s):
		return dfDuration
	case v[0] != '-' && dfBytesUnit(s[n:]):
		return dfBytes
	}
	return 0
}

// dfNumber is the length of the decimal number s starts with.
func dfNumber(s string) int {
	i := 0
	for i < len(s) && patDigit(s[i]) {
		i++
	}
	if i == 0 {
		return 0
	}
	if i+1 < len(s) && s[i] == '.' && patDigit(s[i+1]) {
		for i++; i < len(s) && patDigit(s[i]); i++ {
		}
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		j := i + 1
		if j < len(s) && (s[j] == '+' || s[j] == '-') {
			j++
		}
		if j < len(s) && patDigit(s[j]) {
			for i = j; i < len(s) && patDigit(s[i]); i++ {
			}
		}
	}
	return i
}

// dfDurationOK: Go durations, like 12ms, 1.5s, 1h2m3s.
func dfDurationOK(s string) bool {
	for s != "" {
		i := 0
		for i < len(s) && (patDigit(s[i]) || s[i] == '.') {
			i++
		}
		j := i
		for j < len(s) && !patDigit(s[j]) && s[j] != '.' {
			j++
		}
		switch s[i:j] {
		case "ns", "us", "µs", "μs", "ms", "s", "m", "h":
		default:
			return false
		}
		if i == 0 {
			return false
		}
		s = s[j:]
	}
	return true
}

var dfByteUnits = []string{"b", "kb", "kib", "mb", "mib", "gb", "gib", "tb", "tib", "pb", "pib", "eb", "eib"}

// dfBytesUnit: what follows the number in sizes like 20KB, 1.2MiB, 512 B.
func dfBytesUnit(u string) bool {
	u = strings.TrimPrefix(u, " ")
	return slices.ContainsFunc(dfByteUnits, func(b string) bool { return strings.EqualFold(u, b) })
}

func dfType(kinds uint8, typed bool) string {
	switch {
	case !typed:
		return "string"
	case kinds&dfInt != 0:
		return "int"
	case kinds&dfFloat != 0:
		return "float"
	case kinds&dfBool != 0:
		return "bool"
	case kinds&dfDuration != 0:
		return "duration"
	case kinds&dfBytes != 0:
		return "bytes"
	}
	return "string"
}
