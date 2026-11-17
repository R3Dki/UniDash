package unidash

// pprof.go: profiles in Go's pprof format (github.com/google/pprof, proto/profile.proto), decoded and encoded by hand,
// split by sample type, merged, and turned into flame graph trees. The store keeps one sample type per entry
// (docs/plans/traces.md, Profiles in the store; docs/profiles.md).
//
// The flame tree's JSON, as /api/profiles/merge and /api/profiles/diff send it and ui.flame draws it:
//
//	{"type": "process_cpu:cpu:nanoseconds:cpu:nanoseconds", "unit": "nanoseconds", "total": 1200, "profiles": 6,
//	 "names": ["total", "main.main", "main.work", "runtime.mallocgc"],
//	 "nodes": [[0, 0, 0, 1200], [1, 1, 0, 1200], [2, 2, 1000, 1100], [3, 3, 100, 100]]}
//
// nodes are [name, depth, self, total], depth first: each node's children come right after it, sorted by name, so a
// node starts where its parent starts plus the totals of the siblings before it. names[node[0]] is its function;
// the root (depth 0) is "total", and "other" holds the small children cut to keep the tree under max nodes. Self is
// what was spent in the function itself, total that plus what it called. A diff ("diff": true, "total2") has
// [name, depth, self, total, self2, total2]: the first range, then the second. profiles (and profiles2) count the
// profiles merged.

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
)

// What a pprof may hold, so a small one can't turn into a huge one when unzipped, split, merged or drawn
// (docs/profiles.md, Limits).
const (
	pprofMaxBytes      = 64 << 20  // a pprof unzipped: the most Rules.MaxProfile (Longest profile) may be
	pprofRcvBytes      = 16 << 20  // what receivers, which have no Rules, unzip a pushed pprof or JFR recording to
	pprofPushBytes     = 128 << 20 // what one push's profiles may come to in all (pprofPush)
	pprofMaxTypes      = 16        // sample types; profilers send 1 to 8
	pprofMaxSamples    = 1 << 20   // samples
	pprofMaxStack      = 4096      // locations in one sample (async-profiler's deepest is 2048)
	pprofMaxLines      = 64        // lines in one location: functions inlined into each other
	pprofFramesPerByte = 8         // frames (a sample's locations' lines, added up) per byte of the profile, past 64K
)

// pprofProfile is a decoded profile.proto Profile. Strings are indexes into strs; ids are the profile's own.
type pprofProfile struct {
	sampleType               []pprofType
	samples                  []pprofSample
	mappings                 []pprofMapping
	locations                []pprofLocation
	functions                []pprofFunction
	strs                     []string
	dropFrames, keepFrames   int64
	timeNanos, durationNanos int64
	periodType               pprofType
	period                   int64
	comments                 []int64
	defaultSampleType        int64

	mapAt, locAt, funcAt map[uint64]int      // id → index, filled by check
	names                map[uint64][]string // location id → its functions, caller first (frames)
}

type pprofType struct{ typ, unit int64 }

type pprofSample struct {
	locs   []uint64 // leaf first
	values []int64  // one per sample type
	labels []pprofLabel
}

type pprofLabel struct{ key, str, num, numUnit int64 }

type pprofMapping struct {
	id, start, limit, offset uint64
	file, buildID            int64
	flags                    [4]bool // has_functions, has_filenames, has_line_numbers, has_inline_frames
}

type pprofLocation struct {
	id, mapping, address uint64
	lines                []pprofLine // the last is the caller the ones before were inlined into
	folded               bool
}

type pprofLine struct {
	function     uint64
	line, column int64
}

type pprofFunction struct {
	id                         uint64
	name, systemName, filename int64
	startLine                  int64
}

// ---- decoding

// decodePprof decodes a pprof, gzipped (as Go writes them) or not, and checks its references and size.
func decodePprof(b []byte) (*pprofProfile, error) {
	b, err := gunzipPprof(b, pprofMaxBytes)
	if err != nil {
		return nil, err
	}
	return parsePprof(b)
}

// parsePprof decodes an unzipped pprof, as decodePprof does.
func parsePprof(b []byte) (*pprofProfile, error) {
	p := &pprofProfile{}
	err := rcvPB(b, func(num int, v uint64, b []byte) error {
		var err error
		switch num {
		case 1:
			p.sampleType = append(p.sampleType, decodePprofType(b))
		case 2:
			if len(p.samples) == pprofMaxSamples {
				return fmt.Errorf("more than %d samples", pprofMaxSamples)
			}
			var s pprofSample
			err = rcvPB(b, func(num int, v uint64, b []byte) error {
				switch num {
				case 1:
					return ppVarints(v, b, func(x uint64) { s.locs = append(s.locs, x) })
				case 2:
					return ppVarints(v, b, func(x uint64) { s.values = append(s.values, int64(x)) })
				case 3:
					var l pprofLabel
					err := rcvPB(b, func(num int, v uint64, _ []byte) error {
						switch num {
						case 1:
							l.key = int64(v)
						case 2:
							l.str = int64(v)
						case 3:
							l.num = int64(v)
						case 4:
							l.numUnit = int64(v)
						}
						return nil
					})
					s.labels = append(s.labels, l)
					return err
				}
				return nil
			})
			p.samples = append(p.samples, s)
		case 3:
			var m pprofMapping
			err = rcvPB(b, func(num int, v uint64, _ []byte) error {
				switch num {
				case 1:
					m.id = v
				case 2:
					m.start = v
				case 3:
					m.limit = v
				case 4:
					m.offset = v
				case 5:
					m.file = int64(v)
				case 6:
					m.buildID = int64(v)
				case 7, 8, 9, 10:
					m.flags[num-7] = v != 0
				}
				return nil
			})
			p.mappings = append(p.mappings, m)
		case 4:
			var l pprofLocation
			err = rcvPB(b, func(num int, v uint64, b []byte) error {
				switch num {
				case 1:
					l.id = v
				case 2:
					l.mapping = v
				case 3:
					l.address = v
				case 4:
					var ln pprofLine
					err := rcvPB(b, func(num int, v uint64, _ []byte) error {
						switch num {
						case 1:
							ln.function = v
						case 2:
							ln.line = int64(v)
						case 3:
							ln.column = int64(v)
						}
						return nil
					})
					l.lines = append(l.lines, ln)
					return err
				case 5:
					l.folded = v != 0
				}
				return nil
			})
			p.locations = append(p.locations, l)
		case 5:
			var f pprofFunction
			err = rcvPB(b, func(num int, v uint64, _ []byte) error {
				switch num {
				case 1:
					f.id = v
				case 2:
					f.name = int64(v)
				case 3:
					f.systemName = int64(v)
				case 4:
					f.filename = int64(v)
				case 5:
					f.startLine = int64(v)
				}
				return nil
			})
			p.functions = append(p.functions, f)
		case 6:
			p.strs = append(p.strs, string(b))
		case 7:
			p.dropFrames = int64(v)
		case 8:
			p.keepFrames = int64(v)
		case 9:
			p.timeNanos = int64(v)
		case 10:
			p.durationNanos = int64(v)
		case 11:
			p.periodType = decodePprofType(b)
		case 12:
			p.period = int64(v)
		case 13:
			err = ppVarints(v, b, func(x uint64) { p.comments = append(p.comments, int64(x)) })
		case 14:
			p.defaultSampleType = int64(v)
		}
		return err
	})
	if errors.Is(err, errRcvPB) {
		return nil, errors.New("bad pprof: not a profile.proto Profile")
	}
	if err == nil {
		err = p.check(len(b))
	}
	if err != nil {
		return nil, fmt.Errorf("bad pprof: %w", err)
	}
	return p, nil
}

func decodePprofType(b []byte) (t pprofType) {
	rcvPB(b, func(num int, v uint64, _ []byte) error {
		switch num {
		case 1:
			t.typ = int64(v)
		case 2:
			t.unit = int64(v)
		}
		return nil
	})
	return t
}

// ppVarints calls add with a repeated varint field's values, packed (b) or one at a time (v).
func ppVarints(v uint64, b []byte, add func(uint64)) error {
	if b == nil {
		add(v)
		return nil
	}
	for len(b) > 0 {
		x, n := binary.Uvarint(b)
		if n <= 0 {
			return errRcvPB
		}
		add(x)
		b = b[n:]
	}
	return nil
}

// check makes sure every string index and id the profile uses is there, so the rest never looks out of range, and
// that it's no bigger than the limits (pprofMaxTypes…) let it be: drawn, a profile of size bytes (0: any) has at
// most pprofFramesPerByte frames a byte. Its id maps are filled even when it isn't.
func (p *pprofProfile) check(size int) error {
	if len(p.strs) == 0 || p.strs[0] != "" {
		return errors.New("the string table must start with an empty string")
	}
	str := func(is ...int64) bool {
		for _, i := range is {
			if i < 0 || i >= int64(len(p.strs)) {
				return false
			}
		}
		return true
	}
	p.mapAt, p.locAt, p.funcAt = make(map[uint64]int, len(p.mappings)), make(map[uint64]int, len(p.locations)), make(map[uint64]int, len(p.functions))
	for i, m := range p.mappings {
		if m.id == 0 || !str(m.file, m.buildID) {
			return errors.New("a mapping without an id, or with a string out of range")
		}
		p.mapAt[m.id] = i
	}
	for i, f := range p.functions {
		if f.id == 0 || !str(f.name, f.systemName, f.filename) {
			return errors.New("a function without an id, or with a string out of range")
		}
		p.funcAt[f.id] = i
	}
	lines := 0 // the most a location has
	for i, l := range p.locations {
		if _, ok := p.mapAt[l.mapping]; l.id == 0 || l.mapping != 0 && !ok {
			return errors.New("a location without an id, or with a mapping that isn't there")
		}
		for _, ln := range l.lines {
			if _, ok := p.funcAt[ln.function]; ln.function != 0 && !ok {
				return errors.New("a line with a function that isn't there")
			}
		}
		lines = max(lines, len(l.lines))
		p.locAt[l.id] = i
	}
	for _, t := range append(p.sampleType, p.periodType) {
		if !str(t.typ, t.unit) {
			return errors.New("a sample type with a string out of range")
		}
	}
	switch {
	case len(p.sampleType) > pprofMaxTypes:
		return fmt.Errorf("more than %d sample types", pprofMaxTypes)
	case len(p.samples) > pprofMaxSamples:
		return fmt.Errorf("more than %d samples", pprofMaxSamples)
	case lines > pprofMaxLines:
		return fmt.Errorf("a location of more than %d lines", pprofMaxLines)
	}
	frames := 0 // as flameBuilder.add draws them; at most pprofMaxSamples × pprofMaxStack × pprofMaxLines, no overflow
	for _, s := range p.samples {
		if len(s.values) != len(p.sampleType) {
			return errors.New("a sample without one value per sample type")
		}
		if len(s.locs) > pprofMaxStack {
			return fmt.Errorf("a sample of more than %d locations", pprofMaxStack)
		}
		for _, id := range s.locs {
			at, ok := p.locAt[id]
			if !ok {
				return errors.New("a sample with a location that isn't there")
			}
			frames += max(1, len(p.locations[at].lines))
		}
		for _, l := range s.labels {
			if !str(l.key, l.str, l.numUnit) {
				return errors.New("a label with a string out of range")
			}
		}
	}
	if !str(append(p.comments, p.dropFrames, p.keepFrames, p.defaultSampleType)...) {
		return errors.New("a string out of range")
	}
	if size > 0 && frames > pprofFramesPerByte*size+1<<16 {
		return fmt.Errorf("%d frames in %d bytes: more than %d a byte", frames, size, pprofFramesPerByte)
	}
	return nil
}

// gunzipPprof unzips a gzipped pprof, reading no more than limit bytes; anything else comes back as it is. Either
// way, one over limit is refused. (A profile.proto message can't start with gzip's 0x1f 0x8b: that would be field 3
// of wire type 7, which doesn't exist.)
func gunzipPprof(b []byte, limit int) ([]byte, error) {
	tooBig := fmt.Errorf("a profile over the longest profile of %d bytes", limit)
	if len(b) < 2 || b[0] != 0x1f || b[1] != 0x8b {
		if len(b) > limit {
			return nil, tooBig
		}
		return b, nil
	}
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, fmt.Errorf("bad pprof: %w", err)
	}
	out, err := io.ReadAll(io.LimitReader(zr, int64(limit)+1))
	if err != nil {
		return nil, fmt.Errorf("bad pprof: %w", err)
	}
	if len(out) > limit {
		return nil, tooBig
	}
	return out, nil
}

// A pprofPush is what the pprofs of one push of size bytes may unzip to: each at most one bytes (Longest profile;
// pprofRcvBytes on a receiver), all together 256 times the push and 1 MB more, but no more than 32 × one or
// pprofPushBytes. What they make, split or built, counts too (take). So neither the work nor the memory of a push
// grows past what its size allows, however well its profiles zip (real ones zip about 5 to 1).
type pprofPush struct{ one, all, left int }

func newPprofPush(one, size int) *pprofPush {
	all := min(256*size+1<<20, 32*one, pprofPushBytes)
	return &pprofPush{one, all, all}
}

// take counts n bytes against the push.
func (q *pprofPush) take(n int) error {
	if q.left -= n; q.left < 0 {
		return fmt.Errorf("profiles of over %d bytes in one push, unzipped: send fewer at a time", q.all)
	}
	return nil
}

// gunzip unzips one of the push's pprofs (as gunzipPprof), counting it.
func (q *pprofPush) gunzip(b []byte) ([]byte, error) {
	if q.left <= 0 { // all spent: not even unzipped
		return nil, q.take(1)
	}
	raw, err := gunzipPprof(b, q.one)
	if err == nil {
		err = q.take(len(raw))
	}
	return raw, err
}

// decode decodes one of the push's pprofs (as decodePprof), counting it.
func (q *pprofPush) decode(b []byte) (*pprofProfile, error) {
	raw, err := q.gunzip(b)
	if err != nil {
		return nil, err
	}
	return parsePprof(raw)
}

func gzipPprof(b []byte) []byte {
	var out bytes.Buffer
	w, _ := gzip.NewWriterLevel(&out, gzip.BestSpeed)
	w.Write(b)
	w.Close()
	return out.Bytes()
}

// ---- encoding

// profPB writes protobuf: profile.proto here, Pyroscope's messages in pyroscopeapi.go. Zero numbers are left out,
// as proto3 does; strings and messages are always written (a string table needs its "").
type profPB []byte

func (b *profPB) tag(num, wire int) { *b = binary.AppendUvarint(*b, uint64(num)<<3|uint64(wire)) }

func (b *profPB) uint(num int, v uint64) {
	if v != 0 {
		b.tag(num, 0)
		*b = binary.AppendUvarint(*b, v)
	}
}

func (b *profPB) int(num int, v int64) { b.uint(num, uint64(v)) }

func (b *profPB) bool(num int, v bool) {
	if v {
		b.uint(num, 1)
	}
}

func (b *profPB) str(num int, s string) {
	b.tag(num, 2)
	*b = binary.AppendUvarint(*b, uint64(len(s)))
	*b = append(*b, s...)
}

func (b *profPB) bytes(num int, d []byte) {
	b.tag(num, 2)
	*b = binary.AppendUvarint(*b, uint64(len(d)))
	*b = append(*b, d...)
}

func (b *profPB) double(num int, f float64) {
	if f != 0 {
		b.tag(num, 1)
		*b = binary.LittleEndian.AppendUint64(*b, math.Float64bits(f))
	}
}

func (b *profPB) msg(num int, f func(m *profPB)) {
	var m profPB
	f(&m)
	b.bytes(num, m)
}

func (b *profPB) packed(num int, vs []uint64) {
	if len(vs) == 0 {
		return
	}
	var m []byte
	for _, v := range vs {
		m = binary.AppendUvarint(m, v)
	}
	b.bytes(num, m)
}

func (b *profPB) packedInts(num int, vs []int64) {
	u := make([]uint64, len(vs))
	for i, v := range vs {
		u[i] = uint64(v)
	}
	b.packed(num, u)
}

// encode writes the profile as profile.proto, uncompressed.
func (p *pprofProfile) encode() []byte {
	var b profPB
	for _, t := range p.sampleType {
		b.msg(1, func(m *profPB) { m.int(1, t.typ); m.int(2, t.unit) })
	}
	for _, s := range p.samples {
		b.msg(2, func(m *profPB) {
			m.packed(1, s.locs)
			m.packedInts(2, s.values)
			for _, l := range s.labels {
				m.msg(3, func(n *profPB) { n.int(1, l.key); n.int(2, l.str); n.int(3, l.num); n.int(4, l.numUnit) })
			}
		})
	}
	for _, mp := range p.mappings {
		b.msg(3, func(m *profPB) {
			m.uint(1, mp.id)
			m.uint(2, mp.start)
			m.uint(3, mp.limit)
			m.uint(4, mp.offset)
			m.int(5, mp.file)
			m.int(6, mp.buildID)
			for i, f := range mp.flags {
				m.bool(7+i, f)
			}
		})
	}
	for _, l := range p.locations {
		b.msg(4, func(m *profPB) {
			m.uint(1, l.id)
			m.uint(2, l.mapping)
			m.uint(3, l.address)
			for _, ln := range l.lines {
				m.msg(4, func(n *profPB) { n.uint(1, ln.function); n.int(2, ln.line); n.int(3, ln.column) })
			}
			m.bool(5, l.folded)
		})
	}
	for _, f := range p.functions {
		b.msg(5, func(m *profPB) {
			m.uint(1, f.id)
			m.int(2, f.name)
			m.int(3, f.systemName)
			m.int(4, f.filename)
			m.int(5, f.startLine)
		})
	}
	for _, s := range p.strs {
		b.str(6, s)
	}
	b.int(7, p.dropFrames)
	b.int(8, p.keepFrames)
	b.int(9, p.timeNanos)
	b.int(10, p.durationNanos)
	if p.periodType != (pprofType{}) {
		b.msg(11, func(m *profPB) { m.int(1, p.periodType.typ); m.int(2, p.periodType.unit) })
	}
	b.int(12, p.period)
	b.packedInts(13, p.comments)
	b.int(14, p.defaultSampleType)
	return b
}

// ---- types

// typeID is Pyroscope's id of sample type i: name:sample_type:sample_unit:period_type:period_unit.
func (p *pprofProfile) typeID(i int, name string) string {
	t := p.sampleType[i]
	return name + ":" + p.strs[t.typ] + ":" + p.strs[t.unit] + ":" + p.strs[p.periodType.typ] + ":" + p.strs[p.periodType.unit]
}

// name is the name Pyroscope gives a profile (its __name__) when the sender gives none, from its sample types as
// Go's, Java's and the eBPF profilers' are: process_cpu, memory, goroutines, block, wall, else the first type.
// Go's mutex profiles look like block ones: senders name them (labels' __name__, or /ingest's app.mutex).
func (p *pprofProfile) name() string {
	has := map[string]bool{p.strs[p.periodType.typ]: true}
	for _, t := range p.sampleType {
		has[p.strs[t.typ]] = true
	}
	switch {
	case has["cpu"]:
		return "process_cpu"
	case has["space"] || has["alloc_objects"] || has["alloc_space"] || has["inuse_objects"] || has["inuse_space"]:
		return "memory"
	case has["goroutine"] || has["goroutines"]:
		return "goroutines"
	case has["contentions"] || has["delay"]:
		return "block"
	case has["wall"]:
		return "wall"
	case len(p.sampleType) > 0 && p.strs[p.sampleType[0].typ] != "":
		return p.strs[p.sampleType[0].typ]
	}
	return "unknown"
}

// profileTypeNamed is a type id with the profile's name replaced: a sender's __name__ wins over profile.name's guess.
func profileTypeNamed(typeID, name string) string {
	if name == "" {
		return typeID
	}
	_, rest, _ := strings.Cut(typeID, ":")
	return name + ":" + rest
}

// valueIndex is the sample type a flame graph shows: the default one, else the last, as go tool pprof picks.
func (p *pprofProfile) valueIndex() int {
	for i, t := range p.sampleType {
		if p.defaultSampleType != 0 && t.typ == p.defaultSampleType {
			return i
		}
	}
	return len(p.sampleType) - 1
}

// total is the sum of a profile's values of the sample type valueIndex picks.
func (p *pprofProfile) total() int64 {
	vi := p.valueIndex()
	var t int64
	for i := range p.samples {
		if vi >= 0 {
			t += p.samples[i].values[vi]
		}
	}
	return t
}

// ---- building: splitting and merging

// pprofBuilder makes a profile out of parts of others: strings, functions, mappings and locations are kept once
// each, and samples with the same stack (by function names, files and lines; and labels, if kept) add up.
type pprofBuilder struct {
	p       pprofProfile
	labels  bool // keep samples' labels, which then tell samples apart
	strIdx  map[string]int64
	funcs   map[pprofFunction]uint64 // by name, system name, file and start line
	maps    map[[2]int64]uint64      // by file and build id
	locs    map[string]uint64
	samples map[string]int
	key     []byte
}

func newPprofBuilder(labels bool) *pprofBuilder {
	return &pprofBuilder{p: pprofProfile{strs: []string{""}}, labels: labels, strIdx: map[string]int64{"": 0},
		funcs: map[pprofFunction]uint64{}, maps: map[[2]int64]uint64{}, locs: map[string]uint64{}, samples: map[string]int{}}
}

func (b *pprofBuilder) str(s string) int64 {
	i, ok := b.strIdx[s]
	if !ok {
		i = int64(len(b.p.strs))
		b.strIdx[s] = i
		b.p.strs = append(b.p.strs, s)
	}
	return i
}

func (b *pprofBuilder) sampleType(typ, unit string) {
	b.p.sampleType = append(b.p.sampleType, pprofType{b.str(typ), b.str(unit)})
}

func (b *pprofBuilder) function(name, system, file string, start int64) uint64 {
	k := pprofFunction{name: b.str(name), systemName: b.str(system), filename: b.str(file), startLine: start}
	if id := b.funcs[k]; id != 0 {
		return id
	}
	id := uint64(len(b.p.functions) + 1)
	b.funcs[k] = id
	k.id = id
	b.p.functions = append(b.p.functions, k)
	return id
}

func (b *pprofBuilder) mapping(m pprofMapping, file, buildID string) uint64 {
	k := [2]int64{b.str(file), b.str(buildID)}
	if id := b.maps[k]; id != 0 {
		return id
	}
	m.id, m.file, m.buildID = uint64(len(b.p.mappings)+1), k[0], k[1]
	b.maps[k] = m.id
	b.p.mappings = append(b.p.mappings, m)
	return m.id
}

// location returns the id of the location with these lines (functions already the builder's), or, without lines,
// this mapping and address.
func (b *pprofBuilder) location(mapping, address uint64, lines []pprofLine, folded bool) uint64 {
	key := binary.AppendUvarint(nil, uint64(len(lines)))
	for _, ln := range lines {
		key = binary.AppendVarint(binary.AppendUvarint(key, ln.function), ln.line)
	}
	if len(lines) == 0 {
		key = binary.AppendUvarint(binary.AppendUvarint(key, mapping), address)
	}
	if id := b.locs[string(key)]; id != 0 {
		return id
	}
	id := uint64(len(b.p.locations) + 1)
	b.locs[string(key)] = id
	b.p.locations = append(b.p.locations, pprofLocation{id: id, mapping: mapping, address: address, lines: lines, folded: folded})
	return id
}

// sample adds values to the sample with this stack (and labels, if kept), adding it if it's new.
func (b *pprofBuilder) sample(locs []uint64, vals []int64, labels []pprofLabel) {
	key := binary.AppendUvarint(b.key[:0], uint64(len(locs)))
	for _, id := range locs {
		key = binary.AppendUvarint(key, id)
	}
	if !b.labels {
		labels = nil
	}
	for _, l := range labels {
		key = binary.AppendVarint(binary.AppendVarint(binary.AppendVarint(binary.AppendVarint(key, l.key), l.str), l.num), l.numUnit)
	}
	b.key = key
	if at, ok := b.samples[string(key)]; ok {
		for j, v := range vals {
			b.p.samples[at].values[j] += v
		}
		return
	}
	b.samples[string(key)] = len(b.p.samples)
	b.p.samples = append(b.p.samples, pprofSample{slices.Clone(locs), slices.Clone(vals), labels})
}

// add adds p's samples with their values at idx, each times scale[j] (nil: 1). Samples left with no value don't come.
func (b *pprofBuilder) add(p *pprofProfile, idx []int, scale []int64) {
	fns, maps, locs := map[uint64]uint64{}, map[uint64]uint64{}, map[uint64]uint64{}
	location := func(id uint64) uint64 {
		if nid, ok := locs[id]; ok {
			return nid
		}
		l := &p.locations[p.locAt[id]]
		var m uint64
		if l.mapping != 0 {
			var ok bool
			if m, ok = maps[l.mapping]; !ok {
				pm := p.mappings[p.mapAt[l.mapping]]
				m = b.mapping(pm, p.strs[pm.file], p.strs[pm.buildID])
				maps[l.mapping] = m
			}
		}
		lines := make([]pprofLine, len(l.lines))
		for i, ln := range l.lines {
			f, ok := fns[ln.function]
			if !ok && ln.function != 0 {
				pf := &p.functions[p.funcAt[ln.function]]
				f = b.function(p.strs[pf.name], p.strs[pf.systemName], p.strs[pf.filename], pf.startLine)
				fns[ln.function] = f
			}
			lines[i] = pprofLine{f, ln.line, ln.column}
		}
		nid := b.location(m, l.address, lines, l.folded)
		locs[id] = nid
		return nid
	}
	vals := make([]int64, len(idx))
	var ids []uint64
	for i := range p.samples {
		s := &p.samples[i]
		zero := true
		for j, k := range idx {
			vals[j] = s.values[k]
			if scale != nil {
				vals[j] *= scale[j]
			}
			zero = zero && vals[j] == 0
		}
		if zero {
			continue
		}
		ids = ids[:0]
		for _, id := range s.locs {
			ids = append(ids, location(id))
		}
		var labels []pprofLabel
		if b.labels {
			for _, l := range s.labels {
				labels = append(labels, pprofLabel{b.str(p.strs[l.key]), b.str(p.strs[l.str]), l.num, b.str(p.strs[l.numUnit])})
			}
		}
		b.sample(ids, vals, labels)
	}
}

// meta copies p's time, duration, period, frame filters and comments.
func (b *pprofBuilder) meta(p *pprofProfile) {
	b.p.timeNanos, b.p.durationNanos, b.p.period = p.timeNanos, p.durationNanos, p.period
	b.p.periodType = pprofType{b.str(p.strs[p.periodType.typ]), b.str(p.strs[p.periodType.unit])}
	b.p.dropFrames, b.p.keepFrames = b.str(p.strs[p.dropFrames]), b.str(p.strs[p.keepFrames])
	for _, c := range p.comments {
		b.comment(p.strs[c])
	}
}

func (b *pprofBuilder) comment(s string) {
	if c := b.str(s); len(b.p.comments) < 64 && !slices.Contains(b.p.comments, c) {
		b.p.comments = append(b.p.comments, c)
	}
}

// profile is what was built, without samples whose values added up to nothing, ready to read as a decoded one.
func (b *pprofBuilder) profile() *pprofProfile {
	b.p.samples = slices.DeleteFunc(b.p.samples, func(s pprofSample) bool {
		return !slices.ContainsFunc(s.values, func(v int64) bool { return v != 0 })
	})
	b.samples = map[string]int{} // indexes moved: no more samples after this
	b.p.check(0)                 // its id maps; what the builder made is always right (decoding checks its size)
	return &b.p
}

// profilePart is one sample type of a pprof, as one store entry holds it.
type profilePart struct {
	typeID string // Pyroscope's profile type id, with profile.name's guess for its name (see profileTypeNamed)
	data   []byte // the pprof with that sample type alone, uncompressed
}

// splitProfile splits a pprof (gzipped or not) into one per sample type, each with only what its samples use.
// Sample types without samples are left out.
func splitProfile(pprof []byte) ([]profilePart, error) {
	p, err := decodePprof(pprof)
	if err != nil {
		return nil, err
	}
	if len(p.sampleType) == 0 {
		return nil, errors.New("bad pprof: no sample types")
	}
	name := p.name()
	var out []profilePart
	for i := range p.sampleType {
		b := newPprofBuilder(true)
		b.sampleType(p.strs[p.sampleType[i].typ], p.strs[p.sampleType[i].unit])
		b.meta(p)
		b.add(p, []int{i}, nil)
		if q := b.profile(); len(q.samples) > 0 {
			out = append(out, profilePart{p.typeID(i, name), q.encode()})
		}
	}
	return out, nil
}

// pprofMerger merges profiles of the same sample types one at a time, as a query reads them. Samples' labels go.
type pprofMerger struct {
	b      *pprofBuilder
	types  []string // each sample type's "type/unit", from the first profile
	t0, t1 int64    // the time the profiles cover
	n      int
}

func newPprofMerger() *pprofMerger { return &pprofMerger{b: newPprofBuilder(false)} }

func (m *pprofMerger) add(p *pprofProfile) error {
	idx := make([]int, len(p.sampleType))
	if m.n == 0 {
		for i, t := range p.sampleType {
			m.types = append(m.types, p.strs[t.typ]+"/"+p.strs[t.unit])
			m.b.sampleType(p.strs[t.typ], p.strs[t.unit])
			idx[i] = i
		}
		m.b.meta(p)
		m.b.p.defaultSampleType = m.b.str(p.strs[p.defaultSampleType])
	} else {
		if len(p.sampleType) != len(m.types) {
			return errors.New("profiles of different types can't be merged")
		}
		for j, want := range m.types {
			idx[j] = slices.IndexFunc(p.sampleType, func(t pprofType) bool { return p.strs[t.typ]+"/"+p.strs[t.unit] == want })
			if idx[j] < 0 {
				return errors.New("profiles of different types can't be merged")
			}
		}
		for _, c := range p.comments {
			m.b.comment(p.strs[c])
		}
	}
	m.b.add(p, idx, nil)
	if p.timeNanos > 0 {
		if m.t0 == 0 || p.timeNanos < m.t0 {
			m.t0 = p.timeNanos
		}
		m.t1 = max(m.t1, p.timeNanos+p.durationNanos)
	}
	m.n++
	return nil
}

// profile is the merged profile: nil if nothing was added.
func (m *pprofMerger) profile() *pprofProfile {
	if m.n == 0 {
		return nil
	}
	p := m.b.profile()
	p.timeNanos, p.durationNanos = m.t0, m.t1-m.t0
	return p
}

// mergeProfiles merges pprofs (gzipped or not) of the same sample types into one, uncompressed: samples with the same
// stack, by function names, files and lines, add up; their labels go.
func mergeProfiles(parts [][]byte) ([]byte, error) {
	m := newPprofMerger()
	for _, b := range parts {
		p, err := decodePprof(b)
		if err != nil {
			return nil, err
		}
		if err := m.add(p); err != nil {
			return nil, err
		}
	}
	p := m.profile()
	if p == nil {
		return nil, errors.New("no profiles to merge")
	}
	return p.encode(), nil
}

// pprofDelta is cur minus prev for the sample types marked cumulative (Go's allocations, mutex and block profiles
// count from the program's start), as cur for the others. Samples left at nothing go.
func pprofDelta(cur, prev *pprofProfile, cumulative []bool) (*pprofProfile, error) {
	b := newPprofBuilder(true)
	idx, scale := make([]int, len(cur.sampleType)), make([]int64, len(cur.sampleType))
	for i, t := range cur.sampleType {
		b.sampleType(cur.strs[t.typ], cur.strs[t.unit])
		idx[i] = slices.IndexFunc(prev.sampleType, func(u pprofType) bool { return prev.strs[u.typ] == cur.strs[t.typ] })
		if idx[i] < 0 {
			return nil, errors.New("prev_profile has other sample types than profile")
		}
		if i < len(cumulative) && cumulative[i] {
			scale[i] = -1
		}
	}
	b.meta(cur)
	all := make([]int, len(cur.sampleType))
	for i := range all {
		all[i] = i
	}
	b.add(cur, all, nil)
	b.add(prev, idx, scale)
	for _, s := range b.p.samples { // a stack only prev has would go negative
		for j, v := range s.values {
			s.values[j] = max(v, 0)
		}
	}
	return b.profile(), nil
}

// ---- flame graphs

// flameNode is a function in a flame graph, under the function that called it.
type flameNode struct {
	name        string
	self, total [2]int64 // the profile's (or a diff's first range's), and a diff's second
	kids        []*flameNode
}

// flameBuilder adds profiles into one flame graph tree.
type flameBuilder struct {
	root *flameNode
	kids map[flameKey]*flameNode
}

type flameKey struct {
	parent *flameNode
	name   string
}

func newFlameBuilder() *flameBuilder {
	return &flameBuilder{root: &flameNode{name: "total"}, kids: map[flameKey]*flameNode{}}
}

// frames is the functions of location id, caller first (a location's inlined ones come callee first); an address
// for one not symbolized.
func (p *pprofProfile) frames(id uint64) []string {
	if p.names == nil {
		p.names = make(map[uint64][]string, len(p.locations))
		for _, l := range p.locations {
			var ns []string
			for i := len(l.lines) - 1; i >= 0; i-- {
				name := "unknown"
				if f := l.lines[i].function; f != 0 && p.strs[p.functions[p.funcAt[f]].name] != "" {
					name = p.strs[p.functions[p.funcAt[f]].name]
				}
				ns = append(ns, name)
			}
			if len(ns) == 0 {
				ns = []string{"0x" + strconv.FormatUint(l.address, 16)}
			}
			p.names[l.id] = ns
		}
	}
	return p.names[id]
}

// averaged says whether a profile of one sample type was sent to be averaged over time rather than added up
// (Pyroscope's aggregationType=average, or sample_type_config's aggregation): a comment says so.
func (p *pprofProfile) averaged() bool {
	if len(p.sampleType) != 1 {
		return false
	}
	typ := p.strs[p.sampleType[0].typ]
	return slices.ContainsFunc(p.comments, func(c int64) bool {
		return p.strs[c] == profileAverage || p.strs[c] == profileAverage+":"+typ
	})
}

// profileAverage is the comment that marks a profile, or one sample type of it (":" and its name), averaged.
const profileAverage = "aggregation=average"

// divide divides the profile's values by n, rounded.
func (p *pprofProfile) divide(n int64) {
	for _, s := range p.samples {
		for j, v := range s.values {
			s.values[j] = (v + n/2) / n
		}
	}
}

// A flame graph tree is built with at most flameMaxNodes nodes (and an "other" under some of them), its stacks
// drawn flameMaxDepth frames deep: past either, the rest of a stack goes into an "other" child. So however many
// profiles a view reads, and whatever they hold, its tree stays small, and the walks over it (tree, flameJSON,
// flamebearer, flameTreeBytes) recurse no deeper than that.
const (
	flameMaxNodes = 1 << 20
	flameMaxDepth = 4096
)

// add adds p's samples, of the sample type valueIndex picks, to side 0 (a profile, a diff's first range) or 1.
func (fb *flameBuilder) add(p *pprofProfile, side int) {
	vi := p.valueIndex()
	if vi < 0 {
		return
	}
	for i := range p.samples {
		s := &p.samples[i]
		v := s.values[vi]
		if v == 0 {
			continue
		}
		n, depth := fb.root, 0
		n.total[side] += v
	stack:
		for j := len(s.locs) - 1; j >= 0; j-- {
			for _, name := range p.frames(s.locs[j]) {
				c := fb.kids[flameKey{n, name}]
				cut := depth == flameMaxDepth || c == nil && len(fb.kids) >= flameMaxNodes
				if cut {
					name, c = "other", fb.kids[flameKey{n, "other"}]
				}
				if c == nil {
					c = &flameNode{name: name}
					fb.kids[flameKey{n, name}] = c
					n.kids = append(n.kids, c)
				}
				n, depth = c, depth+1
				n.total[side] += v
				if cut {
					break stack
				}
			}
		}
		n.self[side] += v
	}
}

func (n *flameNode) size() int64 { return max(n.total[0], -n.total[0], n.total[1], -n.total[1]) }

// tree finishes the tree: children sorted by name, and those outside the biggest maxNodes nodes (0: no limit) put
// together in an "other" child of their parent. Of the nodes as small as the smallest kept, only as many as fit
// stay, callers first. The builder is done after it.
func (fb *flameBuilder) tree(maxNodes int) *flameNode {
	cut := maxNodes > 0 && len(fb.kids) > maxNodes
	var least int64
	ties := 0 // nodes of size least that still fit
	if cut {
		sizes := make([]int64, 0, len(fb.kids))
		for _, n := range fb.kids {
			sizes = append(sizes, n.size())
		}
		slices.Sort(sizes)
		least, ties = sizes[len(sizes)-maxNodes], maxNodes
		for _, s := range sizes {
			if s > least {
				ties--
			}
		}
	}
	var walk func(n *flameNode)
	walk = func(n *flameNode) {
		var other *flameNode
		n.kids = slices.DeleteFunc(n.kids, func(c *flameNode) bool {
			if s := c.size(); !cut || s > least || s == least && ties > 0 {
				if cut && s == least {
					ties--
				}
				return false
			}
			if other == nil {
				other = &flameNode{name: "other"}
			}
			for i := range 2 {
				other.self[i] += c.total[i]
				other.total[i] += c.total[i]
			}
			return true
		})
		slices.SortFunc(n.kids, func(a, b *flameNode) int { return strings.Compare(a.name, b.name) })
		if other != nil {
			n.kids = append(n.kids, other)
		}
		for _, c := range n.kids {
			walk(c)
		}
	}
	walk(fb.root)
	fb.kids = nil
	return fb.root
}

// flameTree is a pprof's flame graph tree, cut to about maxNodes nodes (0: no limit).
func flameTree(pprof []byte, maxNodes int) (*flameNode, error) {
	p, err := decodePprof(pprof)
	if err != nil {
		return nil, err
	}
	fb := newFlameBuilder()
	fb.add(p, 0)
	return fb.tree(maxNodes), nil
}

// flameDiff is the diff tree of two pprofs: a's values first, b's second.
func flameDiff(a, b []byte, maxNodes int) (*flameNode, error) {
	fb := newFlameBuilder()
	for side, raw := range [][]byte{a, b} {
		p, err := decodePprof(raw)
		if err != nil {
			return nil, err
		}
		fb.add(p, side)
	}
	return fb.tree(maxNodes), nil
}

// flameJSON is the tree as the API sends it (see the top of this file); the caller adds type and unit.
func flameJSON(root *flameNode, diff bool) map[string]any {
	names, at := []string{}, map[string]int64{}
	nodes := [][]int64{}
	var walk func(n *flameNode, depth int64)
	walk = func(n *flameNode, depth int64) {
		i, ok := at[n.name]
		if !ok {
			i = int64(len(names))
			at[n.name] = i
			names = append(names, n.name)
		}
		node := []int64{i, depth, n.self[0], n.total[0]}
		if diff {
			node = append(node, n.self[1], n.total[1])
		}
		nodes = append(nodes, node)
		for _, c := range n.kids {
			walk(c, depth+1)
		}
	}
	walk(root, 0)
	out := map[string]any{"names": names, "nodes": nodes, "total": root.total[0]}
	if diff {
		out["diff"], out["total2"] = true, root.total[1]
	}
	return out
}

// flamebearer is the tree as Pyroscope's API sends it: names, and per level its nodes as [x, total, self, name]
// ([x, total, self, x2, total2, self2, name] for a diff), each x counted from where the node before it ends.
func flamebearer(root *flameNode, diff bool) (names []string, levels [][]int64, maxSelf int64) {
	at := map[string]int64{}
	var walk func(n *flameNode, level int, x [2]int64)
	walk = func(n *flameNode, level int, x [2]int64) {
		i, ok := at[n.name]
		if !ok {
			i = int64(len(names))
			at[n.name] = i
			names = append(names, n.name)
		}
		if level == len(levels) {
			levels = append(levels, nil)
		}
		if diff {
			levels[level] = append(levels[level], x[0], n.total[0], n.self[0], x[1], n.total[1], n.self[1], i)
		} else {
			levels[level] = append(levels[level], x[0], n.total[0], n.self[0], i)
		}
		maxSelf = max(maxSelf, n.self[0], n.self[1])
		for _, c := range n.kids {
			walk(c, level+1, x)
			x[0], x[1] = x[0]+c.total[0], x[1]+c.total[1]
		}
	}
	walk(root, 0, [2]int64{})
	w := 4
	if diff {
		w = 7
	}
	for _, l := range levels {
		var prev [2]int64
		for i := 0; i < len(l); i += w {
			l[i] -= prev[0]
			prev[0] += l[i] + l[i+1]
			if diff {
				l[i+3] -= prev[1]
				prev[1] += l[i+3] + l[i+4]
			}
		}
	}
	return names, levels, maxSelf
}

// flameTreeBytes is the tree as Pyroscope's tree format writes it (SelectMergeStacktraces with format TREE): depth
// first, each node its name's length and bytes, its self and its number of children, as varints, from a root
// whose name is empty.
func flameTreeBytes(root *flameNode) []byte {
	var b []byte
	var walk func(n *flameNode, name string)
	walk = func(n *flameNode, name string) {
		b = append(binary.AppendUvarint(b, uint64(len(name))), name...)
		b = binary.AppendUvarint(binary.AppendUvarint(b, uint64(max(n.self[0], 0))), uint64(len(n.kids)))
		for _, c := range n.kids {
			walk(c, c.name)
		}
	}
	walk(root, "")
	return b
}
