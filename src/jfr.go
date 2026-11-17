package unidash

// jfr.go: Java Flight Recorder recordings, as async-profiler and Pyroscope's Java agent send them to /ingest (and as
// the JDK writes them), read by hand into pprof profiles: CPU or wall clock samples, allocations, monitor waits and
// parking (docs/profiles.md).
//
// A recording is chunks. Each is a 68-byte header (magic "FLR\0", version, chunk size, offsets of its last constant
// pool and of its metadata, start time, duration, start ticks, ticks a second, flags), then events: each its size
// and type id, then its fields. The metadata event (type 0) names every type and its fields; constant pool events
// (type 1) hold the values events refer to by key: stack traces, methods, classes, symbols, threads. Numbers are
// LEB128 varints, as both write them ("compressed integers"); floats, doubles, booleans and bytes are raw.

import (
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

var errJFR = errors.New("bad JFR recording")

type jfrClass struct {
	name   string
	fields []jfrField
	at     map[string]int // field name → index
}

type jfrField struct {
	name  string
	class int64
	cp    bool // a constant pool key
	array bool
}

// jfrRef is a value in a constant pool: of its class, by key.
type jfrRef struct{ class, key int64 }

// jfrChunk is a chunk being read.
type jfrChunk struct {
	b                                      []byte
	classes                                map[int64]*jfrClass
	byName                                 map[string]int64
	pools                                  map[int64]map[int64]any
	start, duration, startTicks, perSecond int64
	left                                   int // values it may still decode (spend)
}

// spend takes n values from the chunk's budget, failing r past it. Values of a class without fields take no bytes,
// so without one a few bytes could decode to any number of them; with it, a chunk decodes to at most twice as many
// values as it has bytes (real ones come to well under one a byte).
func (c *jfrChunk) spend(r *jfrReader, n int) bool {
	if c.left -= n; c.left < 0 {
		r.fail()
		return false
	}
	return true
}

type jfrReader struct {
	b   []byte
	pos int
	err error
}

func (r *jfrReader) fail() {
	if r.err == nil {
		r.err = errJFR
	}
	r.pos = len(r.b)
}

// varint reads a LEB128 number of up to 9 bytes, the last one's 8 bits all used.
func (r *jfrReader) varint() int64 {
	var v uint64
	for i := range 9 {
		if r.pos >= len(r.b) {
			r.fail()
			return 0
		}
		c := r.b[r.pos]
		r.pos++
		if i == 8 {
			v |= uint64(c) << 56
			break
		}
		v |= uint64(c&0x7f) << (7 * i)
		if c < 0x80 {
			break
		}
	}
	return int64(v)
}

// count reads a number of things to come, each at least a byte, so a broken one can't ask for more.
func (r *jfrReader) count() int {
	n := r.varint()
	if n < 0 || n > int64(len(r.b)-r.pos) {
		r.fail()
		return 0
	}
	return int(n)
}

func (r *jfrReader) raw(n int) []byte {
	if n < 0 || n > len(r.b)-r.pos {
		r.fail()
		return nil
	}
	r.pos += n
	return r.b[r.pos-n : r.pos]
}

// str reads a string: null, empty, a key of the string constant pool (a jfrRef), UTF-8, chars or Latin-1.
func (r *jfrReader) str(stringClass int64) any {
	b := r.raw(1)
	if b == nil {
		return ""
	}
	switch b[0] {
	case 0, 1:
		return ""
	case 2:
		return jfrRef{stringClass, r.varint()}
	case 3:
		return string(r.raw(r.count()))
	case 4:
		n := r.count()
		rs := make([]rune, 0, n)
		for range n {
			rs = append(rs, rune(r.varint()))
		}
		return string(rs)
	case 5:
		b := r.raw(r.count())
		out := make([]byte, 0, len(b))
		for _, c := range b {
			out = utf8.AppendRune(out, rune(c))
		}
		return string(out)
	}
	r.fail()
	return ""
}

// jfrElem is an element of the metadata: a name, attributes and children.
type jfrElem struct {
	name  string
	attrs map[string]string
	kids  []*jfrElem
}

func (r *jfrReader) elem(strs []string, depth int) *jfrElem {
	str := func() string {
		if i := r.varint(); i >= 0 && i < int64(len(strs)) {
			return strs[i]
		}
		r.fail()
		return ""
	}
	if depth > 32 {
		r.fail()
		return &jfrElem{}
	}
	e := &jfrElem{name: str(), attrs: map[string]string{}}
	for n := r.count(); n > 0 && r.err == nil; n-- {
		k := str()
		e.attrs[k] = str()
	}
	for n := r.count(); n > 0 && r.err == nil; n-- {
		e.kids = append(e.kids, r.elem(strs, depth+1))
	}
	return e
}

// metadata reads the metadata event at off: its strings, then its elements, whose classes are the types.
func (c *jfrChunk) metadata(off int64) error {
	if off < 68 || off >= int64(len(c.b)) {
		return errJFR
	}
	r := &jfrReader{b: c.b, pos: int(off)}
	size := r.varint()
	if r.varint() != 0 || size <= 0 || size > int64(len(c.b))-off { // not off+size, which a huge size wraps
		return errJFR
	}
	r.b = c.b[:off+size]
	r.varint() // start
	r.varint() // duration
	r.varint() // metadata id
	strs := make([]string, r.count())
	for i := range strs {
		strs[i], _ = r.str(0).(string)
	}
	root := r.elem(strs, 0)
	if r.err != nil {
		return r.err
	}
	c.classes, c.byName = map[int64]*jfrClass{}, map[string]int64{}
	for _, m := range root.kids {
		if m.name != "metadata" {
			continue
		}
		for _, k := range m.kids {
			if k.name != "class" {
				continue
			}
			id, err := strconv.ParseInt(k.attrs["id"], 10, 64)
			if err != nil {
				return errJFR
			}
			cl := &jfrClass{name: k.attrs["name"], at: map[string]int{}}
			for _, f := range k.kids {
				if f.name != "field" {
					continue
				}
				fc, err := strconv.ParseInt(f.attrs["class"], 10, 64)
				if err != nil {
					return errJFR
				}
				cl.at[f.attrs["name"]] = len(cl.fields)
				cl.fields = append(cl.fields, jfrField{f.attrs["name"], fc, f.attrs["constantPool"] == "true", f.attrs["dimension"] == "1"})
			}
			c.classes[id], c.byName[cl.name] = cl, id
		}
	}
	return nil
}

// value reads a field's value: an array, a constant pool key, or the value itself.
func (c *jfrChunk) value(r *jfrReader, f jfrField, depth int) any {
	one := func() any {
		if f.cp {
			return jfrRef{f.class, r.varint()}
		}
		return c.inline(r, f.class, depth)
	}
	if !f.array {
		return one()
	}
	n := r.count()
	if !c.spend(r, n) {
		return nil
	}
	arr := make([]any, n)
	for i := 0; i < n && r.err == nil; i++ {
		arr[i] = one()
	}
	return arr
}

// inline reads a value of a class: a number, a string, or each of its fields' ([]any).
func (c *jfrChunk) inline(r *jfrReader, class int64, depth int) any {
	cl := c.classes[class]
	if cl == nil || depth > 32 || r.err != nil {
		r.fail()
		return nil
	}
	switch cl.name {
	case "boolean", "byte":
		if b := r.raw(1); b != nil {
			return int64(int8(b[0]))
		}
		return int64(0)
	case "short", "char", "int", "long":
		return r.varint()
	case "float":
		if b := r.raw(4); b != nil {
			return float64(math.Float32frombits(binary.BigEndian.Uint32(b)))
		}
		return 0.0
	case "double":
		if b := r.raw(8); b != nil {
			return math.Float64frombits(binary.BigEndian.Uint64(b))
		}
		return 0.0
	case "java.lang.String":
		return r.str(class)
	}
	if !c.spend(r, len(cl.fields)) {
		return nil
	}
	vals := make([]any, len(cl.fields))
	for i, f := range cl.fields {
		vals[i] = c.value(r, f, depth+1)
	}
	return vals
}

// resolve follows constant pool references to the value.
func (c *jfrChunk) resolve(v any) any {
	for range 8 {
		ref, ok := v.(jfrRef)
		if !ok {
			return v
		}
		v = c.pools[ref.class][ref.key]
	}
	return nil
}

// get is the field of a value of the named class, nil if it has none.
func (c *jfrChunk) get(v any, class, field string) any {
	vals, ok := c.resolve(v).([]any)
	cl := c.classes[c.byName[class]]
	if !ok || cl == nil {
		return nil
	}
	if i, ok := cl.at[field]; ok && i < len(vals) {
		return vals[i]
	}
	return nil
}

// text is a value as text: a string, or a symbol's (a value whose first field is its string), going at most 8
// values in, as resolve does: a constant pool entry may refer to itself.
func (c *jfrChunk) text(v any) string {
	for range 8 {
		switch x := c.resolve(v).(type) {
		case string:
			return x
		case []any:
			if len(x) == 0 {
				return ""
			}
			v = x[0]
		default:
			return ""
		}
	}
	return ""
}

func jfrInt(v any) int64 {
	n, _ := v.(int64)
	return n
}

// events calls fn with each event of the chunk (but metadata), its type and a reader of its fields.
func (c *jfrChunk) events(fn func(typ int64, r *jfrReader)) error {
	for pos := 68; pos < len(c.b); {
		r := &jfrReader{b: c.b, pos: pos}
		size := r.varint()
		if r.err != nil || size <= 0 || size > int64(len(c.b)-pos) {
			return errJFR
		}
		r.b = c.b[:pos+int(size)]
		if typ := r.varint(); typ != 0 && r.err == nil {
			fn(typ, r)
		}
		if r.err != nil {
			return r.err
		}
		pos += int(size)
	}
	return nil
}

// jfrKinds are the events made into profiles: the profile's name, its sample types, its period type, and whether it's
// a snapshot, averaged over time (pprofProfile.averaged) rather than added up. Pyroscope has no type for I/O: those
// are io's, time and bytes.
var jfrKinds = map[string]struct {
	name    string
	types   [][2]string
	period  [2]string
	average bool
}{
	"jdk.ExecutionSample":             {"process_cpu", [][2]string{{"cpu", "nanoseconds"}}, [2]string{"cpu", "nanoseconds"}, false},
	"profiler.WallClockSample":        {"wall", [][2]string{{"wall", "nanoseconds"}}, [2]string{"wall", "nanoseconds"}, false},
	"jdk.ObjectAllocationInNewTLAB":   {"memory", [][2]string{{"alloc_in_new_tlab_objects", "count"}, {"alloc_in_new_tlab_bytes", "bytes"}}, [2]string{"space", "bytes"}, false},
	"jdk.ObjectAllocationOutsideTLAB": {"memory", [][2]string{{"alloc_outside_tlab_objects", "count"}, {"alloc_outside_tlab_bytes", "bytes"}}, [2]string{"space", "bytes"}, false},
	"jdk.ObjectAllocationSample":      {"memory", [][2]string{{"alloc_sample_objects", "count"}, {"alloc_sample_bytes", "bytes"}}, [2]string{"space", "bytes"}, false},
	"jdk.JavaMonitorEnter":            {"mutex", [][2]string{{"contentions", "count"}, {"delay", "nanoseconds"}}, [2]string{"contentions", "count"}, false},
	"jdk.ThreadPark":                  {"block", [][2]string{{"contentions", "count"}, {"delay", "nanoseconds"}}, [2]string{"contentions", "count"}, false},
	"profiler.LiveObject":             {"memory", [][2]string{{"inuse_objects", "count"}, {"inuse_space", "bytes"}}, [2]string{"space", "bytes"}, true},
	"jdk.SocketRead":                  {"io", [][2]string{{"socket_read_time", "nanoseconds"}, {"socket_read_bytes", "bytes"}}, [2]string{"io", "count"}, false},
	"jdk.SocketWrite":                 {"io", [][2]string{{"socket_write_time", "nanoseconds"}, {"socket_write_bytes", "bytes"}}, [2]string{"io", "count"}, false},
	"jdk.FileRead":                    {"io", [][2]string{{"file_read_time", "nanoseconds"}, {"file_read_bytes", "bytes"}}, [2]string{"io", "count"}, false},
	"jdk.FileWrite":                   {"io", [][2]string{{"file_write_time", "nanoseconds"}, {"file_write_bytes", "bytes"}}, [2]string{"io", "count"}, false},
}

// jfrProfile is one of a recording's profiles and the name Pyroscope gives it (__name__).
type jfrProfile struct {
	name string
	p    *pprofProfile
}

// jfrProfiles reads a recording (gzipped or not) into a profile per kind of event it has (jfrKinds). suffix is
// /ingest's name's ending: wall makes CPU samples wall clock ones. period (ns) is what a CPU sample stands for when
// the recording doesn't say (its jdk.ActiveSetting for jdk.ExecutionSample's period or interval). labels is
// Pyroscope's LabelsSnapshot (contexts=1: map<int64, Context{labels=1: map<int64, int64>}>, strings=2: map<int64,
// string>), whose labels the samples of each contextId get, span_id among them.
// shortcut: other events (the JDK's GC, class loading, compilation…, which have no stacks to draw), uncompressed
// integers (a JDK setting nobody uses) and JFR's native method samples aren't read; read them once someone needs them.
func jfrProfiles(rec, labels []byte, suffix string, period int64) ([]jfrProfile, error) {
	rec, err := gunzipPprof(rec, pprofRcvBytes)
	if err != nil {
		return nil, err
	}
	contexts, err := jfrContexts(labels)
	if err != nil {
		return nil, err
	}
	builders, names := map[string]*pprofBuilder{}, map[string]string{} // by event class
	var order []string
	var t0, t1 int64
	for len(rec) > 0 {
		if len(rec) < 68 || string(rec[:4]) != "FLR\x00" {
			return nil, errors.New("bad JFR recording: not a Java Flight Recorder chunk")
		}
		size := int64(binary.BigEndian.Uint64(rec[8:]))
		if size < 68 || size > int64(len(rec)) {
			return nil, errors.New("bad JFR recording: a chunk longer than the recording")
		}
		be := func(off int) int64 { return int64(binary.BigEndian.Uint64(rec[off:])) }
		c := &jfrChunk{b: rec[:size], pools: map[int64]map[int64]any{}, start: be(32), duration: be(40), startTicks: be(48), perSecond: be(56),
			left: 2*int(size) + 4096}
		if err := c.metadata(be(24)); err != nil {
			return nil, err
		}
		if c.perSecond <= 0 {
			c.perSecond = 1e9
		}
		if t0 == 0 || c.start < t0 {
			t0 = c.start
		}
		t1 = max(t1, c.start+c.duration)
		// First the constant pools (where they are doesn't matter), and the CPU sampling period.
		sample, setting := c.byName["jdk.ExecutionSample"], c.byName["jdk.ActiveSetting"]
		var settings [][3]any
		err := c.events(func(typ int64, r *jfrReader) {
			switch typ {
			case 1:
				r.varint() // start
				r.varint() // duration
				r.varint() // delta to the checkpoint before
				r.raw(1)   // flush
				for n := r.count(); n > 0 && r.err == nil; n-- {
					class := r.varint()
					if c.pools[class] == nil {
						c.pools[class] = map[int64]any{}
					}
					for k := r.count(); k > 0 && r.err == nil; k-- {
						key := r.varint()
						c.pools[class][key] = c.inline(r, class, 0)
					}
				}
			case setting:
				v := c.inline(r, typ, 0)
				settings = append(settings, [3]any{c.get(v, "jdk.ActiveSetting", "id"), c.get(v, "jdk.ActiveSetting", "name"), c.get(v, "jdk.ActiveSetting", "value")})
			}
		})
		if err != nil {
			return nil, err
		}
		cpuPeriod := period
		for _, st := range settings {
			if name := c.text(st[1]); jfrInt(st[0]) == sample && (name == "period" || name == "interval") {
				if d := jfrDuration(c.text(st[2])); d > 0 {
					cpuPeriod = d
				}
			}
		}
		// Then the events, each a sample of its kind's profile.
		stacks := map[string][]uint64{} // kind and stack trace key → the builder's locations
		err = c.events(func(typ int64, r *jfrReader) {
			cl := c.classes[typ]
			if cl == nil {
				return
			}
			kind, ok := jfrKinds[cl.name]
			if !ok {
				return
			}
			v := c.inline(r, typ, 0)
			field := func(name string) any { return c.get(v, cl.name, name) }
			var vals []int64
			ticks := func(name string) int64 { return jfrInt(field(name)) * 1e9 / c.perSecond }
			switch cl.name {
			case "jdk.ExecutionSample":
				vals = []int64{cpuPeriod}
			case "profiler.WallClockSample":
				vals = []int64{max(1, jfrInt(field("samples"))) * cpuPeriod}
			case "jdk.ObjectAllocationInNewTLAB":
				vals = []int64{1, cmp.Or(jfrInt(field("tlabSize")), jfrInt(field("allocationSize")))}
			case "jdk.ObjectAllocationOutsideTLAB":
				vals = []int64{1, jfrInt(field("allocationSize"))}
			case "jdk.ObjectAllocationSample":
				vals = []int64{1, jfrInt(field("weight"))}
			case "profiler.LiveObject":
				vals = []int64{1, jfrInt(field("allocationSize"))}
			case "jdk.SocketRead", "jdk.FileRead":
				vals = []int64{ticks("duration"), jfrInt(field("bytesRead"))}
			case "jdk.SocketWrite", "jdk.FileWrite":
				vals = []int64{ticks("duration"), jfrInt(field("bytesWritten"))}
			default: // monitor waits and parking
				vals = []int64{1, ticks("duration")}
			}
			name := kind.name
			if name == "process_cpu" && suffix == "wall" {
				name, kind.types, kind.period = "wall", [][2]string{{"wall", "nanoseconds"}}, [2]string{"wall", "nanoseconds"}
			}
			bk := cl.name
			b := builders[bk]
			if b == nil {
				b = newPprofBuilder(true)
				for _, t := range kind.types {
					b.sampleType(t[0], t[1])
				}
				b.p.periodType = pprofType{b.str(kind.period[0]), b.str(kind.period[1])}
				if kind.types[0][1] == "nanoseconds" && len(kind.types) == 1 {
					b.p.period = cpuPeriod
				}
				if kind.average {
					b.comment(profileAverage)
				}
				builders[bk], names[bk] = b, name
				order = append(order, bk)
			}
			st := field("stackTrace")
			key := fmt.Sprint(bk, st)
			locs, ok := stacks[key]
			if !ok {
				frames, _ := c.get(st, "jdk.types.StackTrace", "frames").([]any)
				for _, fr := range frames { // the top of the stack first, as pprof has it
					method := c.get(fr, "jdk.types.StackFrame", "method")
					class := c.text(c.get(c.get(method, "jdk.types.Method", "type"), "java.lang.Class", "name"))
					fn := c.text(c.get(method, "jdk.types.Method", "name"))
					if class != "" {
						fn = class + "." + fn
					}
					f := b.function(fn, fn, "", 0)
					locs = append(locs, b.location(0, 0, []pprofLine{{function: f, line: jfrInt(c.get(fr, "jdk.types.StackFrame", "lineNumber"))}}, false))
				}
				stacks[key] = locs
			}
			var pl []pprofLabel
			if ctx := jfrInt(field("contextId")); ctx != 0 {
				for k, v := range contexts[ctx] {
					pl = append(pl, pprofLabel{key: b.str(k), str: b.str(v)})
				}
			}
			b.sample(locs, vals, pl)
		})
		if err != nil {
			return nil, err
		}
		rec = rec[size:]
	}
	var out []jfrProfile
	for _, k := range order {
		p := builders[k].profile()
		p.timeNanos, p.durationNanos = t0, t1-t0
		if len(p.samples) > 0 {
			out = append(out, jfrProfile{names[k], p})
		}
	}
	return out, nil
}

// jfrDuration reads a setting's duration, like "10 ms", "20ms" or "10000000" (nanoseconds), in nanoseconds.
func jfrDuration(s string) int64 {
	s = strings.TrimSpace(s)
	i := strings.IndexFunc(s, func(r rune) bool { return (r < '0' || r > '9') && r != '.' })
	if i < 0 {
		i = len(s)
	}
	f, err := strconv.ParseFloat(s[:i], 64)
	unit := map[string]float64{"": 1, "ns": 1, "us": 1e3, "ms": 1e6, "s": 1e9}[strings.TrimSpace(s[i:])]
	if err != nil || unit == 0 {
		return 0
	}
	return int64(f * unit)
}

// jfrContexts reads Pyroscope's LabelsSnapshot (gzipped or not): each context id's labels.
func jfrContexts(b []byte) (map[int64]map[string]string, error) {
	if len(b) == 0 {
		return nil, nil
	}
	b, err := gunzipPprof(b, pprofRcvBytes)
	if err != nil {
		return nil, err
	}
	raw := map[int64]map[int64]int64{}
	strs := map[int64]string{}
	err = rcvPB(b, func(num int, _ uint64, b []byte) error {
		var key int64
		var val []byte
		err := rcvPB(b, func(n int, v uint64, f []byte) error { // a map entry: key=1, value=2
			if n == 1 {
				key = int64(v)
			} else if n == 2 {
				val = f
			}
			return nil
		})
		switch num {
		case 1:
			labels := map[int64]int64{}
			rcvPB(val, func(n int, _ uint64, f []byte) error {
				var k, v int64
				rcvPB(f, func(n int, x uint64, _ []byte) error {
					if n == 1 {
						k = int64(x)
					} else if n == 2 {
						v = int64(x)
					}
					return nil
				})
				if n == 1 {
					labels[k] = v
				}
				return nil
			})
			raw[key] = labels
		case 2:
			strs[key] = string(val)
		}
		return err
	})
	if err != nil {
		return nil, errors.New("bad JFR labels: not a LabelsSnapshot")
	}
	out := map[int64]map[string]string{}
	for id, labels := range raw {
		out[id] = map[string]string{}
		for k, v := range labels {
			out[id][strs[k]] = strs[v]
		}
	}
	return out, nil
}
