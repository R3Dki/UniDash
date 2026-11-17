package unidash

import (
	"bytes"
	"encoding/binary"
	"mime/multipart"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// jfrW writes JFR's encodings: LEB128 numbers, UTF-8 strings.
type jfrW struct{ b []byte }

func (w *jfrW) v(x int64) *jfrW {
	u := uint64(x)
	for range 8 {
		if u < 0x80 {
			w.b = append(w.b, byte(u))
			return w
		}
		w.b = append(w.b, byte(u)|0x80)
		u >>= 7
	}
	w.b = append(w.b, byte(u))
	return w
}

func (w *jfrW) s(str string) *jfrW {
	w.b = append(w.b, 3)
	w.v(int64(len(str)))
	w.b = append(w.b, str...)
	return w
}

func (w *jfrW) raw(b ...byte) *jfrW { w.b = append(w.b, b...); return w }

// jfrEventT is an event: its size as five bytes (as async-profiler writes it, to fill in later), type and fields.
func jfrEventT(typ int64, fields []byte) []byte {
	body := append(new(jfrW).v(typ).b, fields...)
	n := len(body) + 5
	return append([]byte{byte(n) | 0x80, byte(n>>7) | 0x80, byte(n>>14) | 0x80, byte(n>>21) | 0x80, byte(n >> 28)}, body...)
}

type jfrClassT struct {
	id     int64
	name   string
	fields [][4]string // name, class id, constantPool, dimension
}

type jfrElemT struct {
	name  string
	attrs [][2]string
	kids  []jfrElemT
}

// jfrMetadataT is the metadata event describing the classes.
func jfrMetadataT(classes []jfrClassT) []byte {
	var strs []string
	at := map[string]int64{}
	str := func(s string) int64 {
		if i, ok := at[s]; ok {
			return i
		}
		at[s] = int64(len(strs))
		strs = append(strs, s)
		return at[s]
	}
	var el jfrW
	var write func(e jfrElemT)
	write = func(e jfrElemT) {
		el.v(str(e.name)).v(int64(len(e.attrs)))
		for _, a := range e.attrs {
			el.v(str(a[0])).v(str(a[1]))
		}
		el.v(int64(len(e.kids)))
		for _, k := range e.kids {
			write(k)
		}
	}
	meta := jfrElemT{name: "metadata"}
	for _, c := range classes {
		ce := jfrElemT{name: "class", attrs: [][2]string{{"name", c.name}, {"id", strconv.FormatInt(c.id, 10)}}}
		for _, f := range c.fields {
			fe := jfrElemT{name: "field", attrs: [][2]string{{"name", f[0]}, {"class", f[1]}}}
			if f[2] != "" {
				fe.attrs = append(fe.attrs, [2]string{"constantPool", "true"})
			}
			if f[3] != "" {
				fe.attrs = append(fe.attrs, [2]string{"dimension", "1"})
			}
			ce.kids = append(ce.kids, fe)
		}
		meta.kids = append(meta.kids, ce)
	}
	write(jfrElemT{name: "root", kids: []jfrElemT{meta, {name: "region"}}})
	w := new(jfrW).v(0).v(0).v(1).v(int64(len(strs)))
	for _, s := range strs {
		w.s(s)
	}
	return jfrEventT(0, append(w.b, el.b...))
}

// jfrChunkT is a chunk: header, events, then the metadata and the constant pool, as async-profiler lays it out.
func jfrChunkT(start int64, classes []jfrClassT, pool []byte, events ...[]byte) []byte {
	body := bytes.Join(events, nil)
	meta := jfrMetadataT(classes)
	cp := jfrEventT(1, pool)
	metaOff := int64(68 + len(body))
	size := metaOff + int64(len(meta)+len(cp))
	h := []byte("FLR\x00")
	h = binary.BigEndian.AppendUint16(h, 2)
	h = binary.BigEndian.AppendUint16(h, 1)
	for _, x := range []int64{size, metaOff + int64(len(meta)), metaOff, start, 10e9, 1000, 1e6} { // ticks a second: 1e6
		h = binary.BigEndian.AppendUint64(h, uint64(x))
	}
	h = binary.BigEndian.AppendUint32(h, 1) // compressed integers
	return slices.Concat(h, body, meta, cp)
}

var jfrClassesT = []jfrClassT{
	{20, "long", nil}, {21, "int", nil}, {22, "boolean", nil}, {23, "java.lang.String", nil},
	{30, "java.lang.Thread", [][4]string{{"javaName", "23", "", ""}}},
	{31, "java.lang.Class", [][4]string{{"name", "32", "y", ""}}},
	{32, "jdk.types.Symbol", [][4]string{{"string", "23", "", ""}}},
	{33, "jdk.types.Method", [][4]string{{"type", "31", "y", ""}, {"name", "32", "y", ""}, {"descriptor", "32", "y", ""}, {"modifiers", "21", "", ""}, {"hidden", "22", "", ""}}},
	{34, "jdk.types.StackFrame", [][4]string{{"method", "33", "y", ""}, {"lineNumber", "21", "", ""}, {"bytecodeIndex", "21", "", ""}, {"type", "36", "y", ""}}},
	{35, "jdk.types.StackTrace", [][4]string{{"truncated", "22", "", ""}, {"frames", "34", "", "1"}}},
	{36, "jdk.types.FrameType", [][4]string{{"description", "23", "", ""}}},
	{101, "jdk.ExecutionSample", [][4]string{{"startTime", "20", "", ""}, {"sampledThread", "30", "y", ""}, {"stackTrace", "35", "y", ""}, {"contextId", "20", "", ""}}},
	{102, "jdk.ObjectAllocationInNewTLAB", [][4]string{{"startTime", "20", "", ""}, {"eventThread", "30", "y", ""}, {"stackTrace", "35", "y", ""},
		{"objectClass", "31", "y", ""}, {"allocationSize", "20", "", ""}, {"tlabSize", "20", "", ""}}},
	{103, "jdk.JavaMonitorEnter", [][4]string{{"startTime", "20", "", ""}, {"duration", "20", "", ""}, {"eventThread", "30", "y", ""}, {"stackTrace", "35", "y", ""},
		{"monitorClass", "31", "y", ""}, {"address", "20", "", ""}}},
	{104, "jdk.ActiveSetting", [][4]string{{"startTime", "20", "", ""}, {"duration", "20", "", ""}, {"eventThread", "30", "y", ""}, {"id", "20", "", ""},
		{"name", "23", "", ""}, {"value", "23", "", ""}}},
	{105, "jdk.GarbageCollection", [][4]string{{"startTime", "20", "", ""}, {"name", "23", "", ""}}},
	{106, "profiler.LiveObject", [][4]string{{"startTime", "20", "", ""}, {"eventThread", "30", "y", ""}, {"stackTrace", "35", "y", ""},
		{"objectClass", "31", "y", ""}, {"allocationSize", "20", "", ""}, {"allocationTime", "20", "", ""}}},
	{107, "jdk.SocketRead", [][4]string{{"startTime", "20", "", ""}, {"duration", "20", "", ""}, {"eventThread", "30", "y", ""}, {"stackTrace", "35", "y", ""},
		{"host", "23", "", ""}, {"address", "23", "", ""}, {"port", "21", "", ""}, {"timeout", "20", "", ""}, {"bytesRead", "20", "", ""}, {"endOfStream", "22", "", ""}}},
	{108, "jdk.FileWrite", [][4]string{{"startTime", "20", "", ""}, {"duration", "20", "", ""}, {"eventThread", "30", "y", ""}, {"stackTrace", "35", "y", ""},
		{"path", "23", "", ""}, {"bytesWritten", "20", "", ""}}},
}

// jfrRecordingT is a recording like async-profiler's: CPU samples every 20 ms (the setting, a pooled string), two
// allocations and a monitor wait, and a GC event nobody reads.
func jfrRecordingT(start int64) []byte {
	pool := new(jfrW).v(0).v(0).v(0).raw(0).v(8) // start, duration, delta, flush; 8 pools
	pool.v(32).v(6)                              // symbols
	for i, s := range []string{"com/shop/Work", "spin", "main", "java/lang/Object", "com/shop/Main", "()V"} {
		pool.v(int64(i + 1)).s(s)
	}
	pool.v(31).v(3).v(1).v(1).v(2).v(5).v(3).v(4)                                   // classes: Work, Main, Object
	pool.v(33).v(2).v(1).v(1).v(2).v(6).v(1).raw(0).v(2).v(2).v(3).v(6).v(9).raw(0) // methods Work.spin, Main.main
	pool.v(36).v(1).v(1).s("Interpreted")
	pool.v(35).v(2)
	pool.v(1).raw(0).v(2).v(1).v(10).v(0).v(1).v(2).v(20).v(0).v(1) // spin (line 10) called by main (line 20)
	pool.v(2).raw(0).v(1).v(2).v(21).v(0).v(1)                      // main alone
	pool.v(30).v(1).v(1).s("main")
	pool.v(23).v(1).v(1).s("20 ms") // a string pool
	pool.v(20).v(0)                 // an empty one
	var events [][]byte
	events = append(events, jfrEventT(104, new(jfrW).v(1000).v(0).v(1).v(101).s("period").raw(2).v(1).b)) // value: string pool 1
	for i, st := range []int64{1, 1, 2} {
		ctx := int64(0)
		if i == 1 {
			ctx = 7
		}
		events = append(events, jfrEventT(101, new(jfrW).v(int64(2000+i)).v(1).v(st).v(ctx).b))
	}
	for range 2 {
		events = append(events, jfrEventT(102, new(jfrW).v(3000).v(1).v(1).v(3).v(24).v(1024).b))
	}
	events = append(events, jfrEventT(103, new(jfrW).v(4000).v(5000).v(1).v(2).v(3).v(0xdead).b)) // 5000 ticks: 5 ms
	events = append(events, jfrEventT(105, new(jfrW).v(5000).s("G1 Young").b))
	events = append(events, jfrEventT(106, new(jfrW).v(6000).v(1).v(1).v(3).v(48).v(5500).b))                                       // a live object of 48 bytes
	events = append(events, jfrEventT(107, new(jfrW).v(7000).v(3000).v(1).v(2).s("db").s("10.0.0.5").v(5432).v(0).v(512).raw(0).b)) // 3 ms, 512 bytes
	events = append(events, jfrEventT(108, new(jfrW).v(8000).v(2000).v(1).v(1).s("/var/log/app.log").v(4096).b))                    // 2 ms, 4096 bytes
	return jfrChunkT(start, jfrClassesT, pool.b, events...)
}

// jfrLabelsT is a LabelsSnapshot: context 7 is span 00f067aa0ba902b7.
func jfrLabelsT() []byte {
	var b profPB
	b.msg(1, func(e *profPB) {
		e.int(1, 7)
		e.msg(2, func(c *profPB) { c.msg(1, func(l *profPB) { l.int(1, 1); l.int(2, 2) }) })
	})
	b.msg(2, func(e *profPB) { e.int(1, 1); e.str(2, "span_id") })
	b.msg(2, func(e *profPB) { e.int(1, 2); e.str(2, "00f067aa0ba902b7") })
	return b
}

func TestJFR(t *testing.T) {
	const t0 = 1_700_000_000e9
	rec := append(jfrRecordingT(t0), jfrRecordingT(t0+10e9)...) // two chunks
	profs, err := jfrProfiles(gzipPprof(rec), jfrLabelsT(), "itimer", 10e6)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]*pprofProfile{}
	for _, jp := range profs {
		if byName[jp.name] == nil || jp.p.strs[jp.p.sampleType[0].typ] == "alloc_in_new_tlab_objects" { // memory: the allocations
			byName[jp.name] = jp.p
		}
	}
	if len(profs) != 6 || byName["process_cpu"] == nil || byName["memory"] == nil || byName["mutex"] == nil || byName["io"] == nil {
		t.Fatalf("profiles: %+v", profs)
	}
	var live, io []*pprofProfile
	for _, jp := range profs {
		switch {
		case jp.name == "memory" && jp.p.strs[jp.p.sampleType[0].typ] == "inuse_objects":
			live = append(live, jp.p)
		case jp.name == "io":
			io = append(io, jp.p)
		}
	}
	if len(live) != 1 || valueSum(live[0], 0) != 2 || valueSum(live[0], 1) != 96 || live[0].typeID(1, "memory") != "memory:inuse_space:bytes:space:bytes" {
		t.Errorf("live objects: %+v", live)
	}
	if parts, _ := splitProfile(live[0].encode()); len(parts) != 2 {
		t.Errorf("live objects split: %d", len(parts))
	} else if q, _ := decodePprof(parts[1].data); !q.averaged() {
		t.Error("live objects aren't averaged: they're a snapshot")
	}
	if len(io) != 2 {
		t.Fatalf("I/O profiles: %d", len(io))
	}
	for _, p := range io {
		want := map[string][2]int64{"socket_read_time": {6e6, 1024}, "file_write_time": {4e6, 8192}}[p.strs[p.sampleType[0].typ]]
		if got := [2]int64{valueSum(p, 0), valueSum(p, 1)}; got != want || stacksOf(t, p.encode()) == nil {
			t.Errorf("%s: %v, want %v", p.typeID(0, "io"), got, want)
		}
	}
	cpu := byName["process_cpu"]
	got := stacksOf(t, cpu.encode())
	if got["com/shop/Main.main;com/shop/Work.spin"] != 4*20e6 || got["com/shop/Main.main"] != 2*20e6 || cpu.period != 20e6 {
		t.Errorf("CPU: %v, period %d", got, cpu.period)
	}
	if cpu.timeNanos != t0 || cpu.durationNanos != 20e9 {
		t.Errorf("CPU covers %d from %d", cpu.durationNanos, cpu.timeNanos)
	}
	if parts, _ := splitProfile(cpu.encode()); len(parts) != 1 || parts[0].typeID != "process_cpu:cpu:nanoseconds:cpu:nanoseconds" {
		t.Errorf("CPU's type: %+v", parts)
	}
	spans := (&profileFilter{spans: map[string]bool{"00f067aa0ba902b7": true}}).apply(cpu)
	if got := stacksOf(t, spans.encode()); len(got) != 1 || got["com/shop/Main.main;com/shop/Work.spin"] != 2*20e6 {
		t.Errorf("the span's samples: %v", got)
	}
	l := cpu.locations[cpu.locAt[cpu.samples[0].locs[0]]]
	if l.lines[0].line != 10 {
		t.Errorf("line %d, want 10", l.lines[0].line)
	}
	mem := byName["memory"]
	if v := []int64{valueSum(mem, 0), valueSum(mem, 1)}; v[0] != 4 || v[1] != 4*1024 || mem.strs[mem.sampleType[0].typ] != "alloc_in_new_tlab_objects" {
		t.Errorf("allocations: %v", v)
	}
	mu := byName["mutex"]
	if v := []int64{valueSum(mu, 0), valueSum(mu, 1)}; v[0] != 2 || v[1] != 2*5e6 || stacksOf(t, mu.encode())["com/shop/Main.main"] == 0 {
		t.Errorf("monitor waits: %v", v)
	}

	wall, _ := jfrProfiles(rec, nil, "wall", 10e6)
	if wall[0].name != "wall" || wall[0].p.typeID(0, "wall") != "wall:wall:nanoseconds:wall:nanoseconds" {
		t.Errorf("wall: %s %s", wall[0].name, wall[0].p.typeID(0, "wall"))
	}
	for _, bad := range [][]byte{[]byte("not a recording"), rec[:100], append([]byte("FLR\x00"), make([]byte, 64)...)} {
		if _, err := jfrProfiles(bad, nil, "", 10e6); err == nil {
			t.Errorf("a broken recording passed: %q", bad[:min(len(bad), 8)])
		}
	}

	// Through /ingest, as the Java agent sends it: multipart, jfr and labels.
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for name, b := range map[string][]byte{"jfr": rec, "labels": jfrLabelsT()} {
		w, _ := mw.CreateFormFile(name, name)
		w.Write(b)
	}
	mw.Close()
	r := httptest.NewRequest("POST", "/ingest?name=shop.itimer%7Benv%3Dprod%7D&format=jfr&sampleRate=100&spyName=javaspy", &body)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	ms, err := pyroscopeIngest(r, newProfileBases().baser(), pprofRcvBytes)
	if err != nil || len(ms) != 6 {
		t.Fatalf("ingest: %v, %d", err, len(ms))
	}
	var names []string
	for _, m := range ms {
		names = append(names, m.Labels["__name__"])
	}
	slices.Sort(names)
	if strings.Join(names, ",") != "io,io,memory,memory,mutex,process_cpu" || ms[0].Labels["service_name"] != "shop" || ms[0].Labels["env"] != "prod" {
		t.Errorf("ingested: %v %v", names, ms[0].Labels)
	}
}
