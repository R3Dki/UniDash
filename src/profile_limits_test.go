package unidash

// Profiles from untrusted senders: each finding of the ingest review (C1, C2, H1, H2, H5, H6, L2) with its own
// input, and fuzz targets that hold every profile decoder to time and memory bounded by its input's size.

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"math"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"strconv"
	"strings"
	"testing"
	"time"
)

// boundedT runs fn, failing t if it allocates more than maxAlloc bytes or takes longer than maxTime.
func boundedT(t testing.TB, what string, maxAlloc uint64, maxTime time.Duration, fn func()) {
	t.Helper()
	if raceOn { // the race detector slows everything, and sync.Pool drops what it's given, so only time counts
		maxAlloc, maxTime = math.MaxUint64, maxTime*10
	}
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	t0 := time.Now()
	fn()
	d := time.Since(t0)
	runtime.ReadMemStats(&m1)
	if a := m1.TotalAlloc - m0.TotalAlloc; a > maxAlloc || d > maxTime {
		t.Errorf("%s: allocated %d KB in %v, over %d KB or %v", what, a>>10, d.Round(time.Millisecond), maxAlloc>>10, maxTime)
	}
}

// bombPprofT is C1's profile: types empty sample types, and one sample of locs times location 1.
func bombPprofT(types, locs int) []byte {
	var b profPB
	for range types {
		b.bytes(1, nil)
	}
	b.msg(2, func(m *profPB) {
		m.bytes(1, bytes.Repeat([]byte{1}, locs))
		m.bytes(2, bytes.Repeat([]byte{1}, types))
	})
	b.msg(4, func(m *profPB) { m.uint(1, 1) })
	b.str(6, "")
	return b
}

// deepPprofT is C2's profile: location 1 of lines empty lines, and one sample of locs times it.
func deepPprofT(lines, locs int) []byte {
	var b profPB
	b.msg(1, func(m *profPB) { m.uint(1, 1); m.uint(2, 2) })
	b.msg(2, func(m *profPB) { m.bytes(1, bytes.Repeat([]byte{1}, locs)); m.bytes(2, []byte{1}) })
	b.msg(4, func(m *profPB) {
		m.uint(1, 1)
		for range lines {
			m.bytes(4, nil)
		}
	})
	for _, s := range []string{"", "cpu", "ns"} {
		b.str(6, s)
	}
	return b
}

// gzipBombT is H5's: n empty samples and a string table, gzipped.
func gzipBombT(n int) []byte {
	return gzipPprof(append(bytes.Repeat([]byte{0x12, 0x00}, n), 0x32, 0x00))
}

// otlpStackT is H6's request: samples empty samples, all on one stack of locs times location 0.
func otlpStackT(samples, locs int) []byte {
	var dict, prof, rp profPB
	dict.str(5, "")
	dict.bytes(2, nil)
	dict.msg(7, func(m *profPB) { m.bytes(1, make([]byte, locs)) })
	prof = profPB(bytes.Repeat([]byte{0x12, 0x00}, samples))
	rp.msg(2, func(m *profPB) { m.bytes(2, prof) })
	var req profPB
	req.bytes(1, rp)
	req.bytes(2, dict)
	return req
}

// jfrSelfRefT is H1's recording: a jdk.ActiveSetting whose name is a constant pool entry S[7] = [ref S 7].
func jfrSelfRefT() []byte {
	classes := []jfrClassT{
		{100, "jdk.ActiveSetting", [][4]string{{"id", "101", "", ""}, {"name", "102", "y", ""}, {"value", "102", "y", ""}}},
		{101, "long", nil},
		{102, "S", [][4]string{{"x", "102", "y", ""}}},
	}
	pool := new(jfrW).v(0).v(0).v(0).raw(0).v(1).v(102).v(1).v(7).v(7)
	return jfrChunkT(1e18, classes, pool.b, jfrEventT(100, new(jfrW).v(1).v(7).v(7).b))
}

// jfrEmptyArraysT is H2's: a constant pool of entries of A{arr: E[]}, E without fields, each array as long as the
// bytes after it.
func jfrEmptyArraysT(n int) []byte {
	classes := []jfrClassT{{102, "A", [][4]string{{"arr", "103", "", "1"}}}, {103, "E", nil}}
	entries := n / 4
	var tail []byte
	for k := entries - 1; k >= 0; k-- {
		tail = append(new(jfrW).v(int64(k)).v(int64(len(tail))).b, tail...)
	}
	pool := new(jfrW).v(0).v(0).v(0).raw(0).v(1).v(102).v(int64(entries)).raw(tail...)
	return jfrChunkT(1e18, classes, pool.b)
}

// jfrHugeMetaT is L2's: a metadata event whose size is near math.MaxInt64.
func jfrHugeMetaT() []byte {
	ev := append(new(jfrW).v(math.MaxInt64-30).v(0).b, make([]byte, 16)...)
	h := binary.BigEndian.AppendUint32([]byte("FLR\x00"), 2<<16|1)
	for _, x := range []int64{int64(68 + len(ev)), 0, 68, 1e18, 10e9, 0, 1e9} {
		h = binary.BigEndian.AppendUint64(h, uint64(x))
	}
	return append(binary.BigEndian.AppendUint32(h, 1), ev...)
}

// flameShape is a tree's node count and depth.
func flameShape(root *flameNode) (nodes, depth int) {
	type at struct {
		n *flameNode
		d int
	}
	for stack := []at{{root, 0}}; len(stack) > 0; {
		x := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		nodes, depth = nodes+1, max(depth, x.d)
		for _, c := range x.n.kids {
			stack = append(stack, at{c, x.d + 1})
		}
	}
	return nodes, depth
}

func TestProfileLimitsC1(t *testing.T) {
	// 32000 sample types × a sample of 32000 locations: 125 KB that split into 1 GB.
	raw := bombPprofT(32000, 32000)
	boundedT(t, "C1", 64<<20, 2*time.Second, func() {
		if _, err := splitProfile(raw); err == nil || !strings.Contains(err.Error(), "sample types") {
			t.Errorf("split: %v", err)
		}
		if _, err := decodePprof(gzipPprof(raw)); err == nil {
			t.Error("decoded")
		}
	})
	// Within the limits, the parts come to no more than a copy per sample type.
	raw = bombPprofT(pprofMaxTypes, pprofMaxStack)
	boundedT(t, "C1 within limits", 16<<20, 2*time.Second, func() {
		parts, err := splitProfile(raw)
		n := 0
		for _, pt := range parts {
			n += len(pt.data)
		}
		if err != nil || len(parts) != pprofMaxTypes || n > (pprofMaxTypes+1)*(len(raw)+1024) {
			t.Errorf("%d parts of %d bytes from %d: %v", len(parts), n, len(raw), err)
		}
	})
	// The store refuses it, and a push's profiles count against what it may come to.
	ls := newSpanTestServer(t).hub.logs.Load()
	if _, err := ls.appendProfiles(1, "desk/otel", "otel", []profileEntry{{ts: 1, pprof: gzipPprof(bombPprofT(32000, 32000))}}, nil); err == nil {
		t.Error("the store took C1's profile")
	}
	q := newPprofPush(1<<20, 100)
	if _, err := q.gunzip(gzipPprof(make([]byte, 2<<20))); err == nil || !strings.Contains(err.Error(), "longest profile") {
		t.Errorf("one over Longest profile: %v", err)
	}
	for i := 0; ; i++ { // 1 MB and 25600 bytes in all for a push of 100 bytes
		if _, err := q.gunzip(gzipPprof(make([]byte, 100<<10))); err != nil {
			if i != 10 || !strings.Contains(err.Error(), "in one push") {
				t.Errorf("the push refused its pprof %d: %v", i, err)
			}
			break
		}
	}
}

func TestProfileLimitsC2(t *testing.T) {
	// A location of 2000 lines, 2000 times in a sample: 4 KB stored, 4M frames deep when drawn.
	if _, err := decodePprof(deepPprofT(2000, 2000)); err == nil || !strings.Contains(err.Error(), "lines") {
		t.Errorf("decoded: %v", err)
	}
	// As deep as the limits allow, with as many frames a byte: drawn flameMaxDepth deep, the rest in "other".
	raw := deepPprofT(pprofMaxLines, pprofMaxStack)
	if _, err := decodePprof(raw); err == nil || !strings.Contains(err.Error(), "frames") {
		t.Errorf("frames a byte: %v", err)
	}
	raw = deepPprofT(pprofMaxLines, 128) // 8192 frames: under 64K
	boundedT(t, "C2", 32<<20, 2*time.Second, func() {
		root, err := flameTree(raw, 16384)
		if err != nil {
			t.Fatal(err)
		}
		nodes, depth := flameShape(root)
		if depth != flameMaxDepth+1 || nodes != flameMaxDepth+2 || root.total[0] != 1 {
			t.Errorf("%d nodes, %d deep, total %d", nodes, depth, root.total[0])
		}
		flameJSON(root, false)
		flamebearer(root, false)
		flameTreeBytes(root)
	})
	// Stored before these limits: left out when read, or drawn only so deep.
	ls := newSpanTestServer(t).hub.logs.Load()
	labels := map[string]string{"__kind": "profile", "__type__": "process_cpu:cpu:ns:cpu:ns", "service_name": "api"}
	now := time.Now().UnixNano()
	if _, err := ls.appendLines(1, "desk/otel", "otel", []parsedLine{{labels: labels, ts: now, line: string(deepPprofT(2000, 2000))},
		{labels: labels, ts: now + 1, line: string(raw)}}, false); err != nil {
		t.Fatal(err)
	}
	ls.sync()
	stored := newFlameBuilder()
	n, err := flameOf(t.Context(), ls, profileStreams(ls, "", nil, nil), 0, math.MaxInt64, nil, stored, 0)
	if nodes, depth := flameShape(stored.tree(16384)); err != nil || n != 1 || depth != flameMaxDepth+1 || nodes != flameMaxDepth+2 {
		t.Errorf("%d profiles drawn, %d nodes, %d deep: %v", n, nodes, depth, err)
	}
	// Past flameMaxNodes, new frames go into "other".
	fb := newFlameBuilder()
	for i := range flameMaxNodes {
		fb.kids[flameKey{nil, strconv.Itoa(i)}] = nil
	}
	p, _ := decodePprof(testPprof(1, map[string]int64{"main;work": 3}))
	fb.add(p, 0)
	if other := fb.kids[flameKey{fb.root, "other"}]; len(fb.kids) != flameMaxNodes+1 || other == nil || other.self[0] != 3 {
		t.Errorf("%d nodes, other %+v", len(fb.kids), other)
	}
	// Nodes of the same size are cut at maxNodes too.
	root, err := flameTree(deepPprofT(1, 1000), 100)
	if nodes, _ := flameShape(root); err != nil || nodes != 102 {
		t.Errorf("%d nodes: %v", nodes, err)
	}
}

func TestProfileLimitsJFR(t *testing.T) {
	// H1: the setting's name refers to itself; text stops after 8 values.
	boundedT(t, "H1", 1<<20, time.Second, func() {
		if _, err := jfrProfiles(jfrSelfRefT(), nil, "", 1e7); err != nil {
			t.Error(err)
		}
	})
	// H2: 16 KB of arrays of values that take no bytes (1.3 GB before).
	rec := jfrEmptyArraysT(16 << 10)
	boundedT(t, "H2", 4<<20, time.Second, func() {
		if _, err := jfrProfiles(rec, nil, "", 1e7); err == nil {
			t.Error("read")
		}
	})
	// L2: a metadata size that wraps off+size.
	if _, err := jfrProfiles(jfrHugeMetaT(), nil, "", 1e7); err == nil {
		t.Error("read")
	}
	// A real recording stays well inside the budget.
	if profs, err := jfrProfiles(jfrRecordingT(1e18), nil, "", 1e7); err != nil || len(profs) == 0 {
		t.Errorf("%d profiles: %v", len(profs), err)
	}
}

func TestProfileLimitsH5(t *testing.T) {
	// 64 MB of empty samples, zipped to 64 KB.
	gz := gzipBombT((pprofMaxBytes - 2) / 2)
	boundedT(t, "H5 at Longest profile", 4<<20, time.Second, func() {
		if _, err := newPprofPush(1<<20, len(gz)).decode(gz); err == nil || !strings.Contains(err.Error(), "longest profile") {
			t.Errorf("decoded: %v", err)
		}
	})
	// Stored profiles are read back with pprofMaxBytes: unzipping it all, then up to the million samples (13.5 GB before).
	boundedT(t, "H5 at pprofMaxBytes", 768<<20, 5*time.Second, func() {
		if _, err := decodePprof(gz); err == nil || !strings.Contains(err.Error(), "samples") {
			t.Errorf("decoded: %v", err)
		}
	})
}

func TestProfileLimitsH6(t *testing.T) {
	// 20000 samples on a stack of 20000 locations: refused, a stack is at most pprofMaxStack.
	if _, err := otlpProfiles(otlpStackT(20000, 20000), true, pprofRcvBytes); err == nil || !strings.Contains(err.Error(), "stack") {
		t.Errorf("decoded: %v", err)
	}
	// As deep as allowed: the stack is walked once, the samples added up first.
	body := otlpStackT(200_000, pprofMaxStack) // 819M steps before
	boundedT(t, "H6", fuzzBound(len(body), 256), time.Second, func() {
		ms, err := otlpProfiles(body, true, pprofRcvBytes)
		if err != nil || len(ms) != 0 { // empty samples: nothing to keep
			t.Errorf("%d profiles: %v", len(ms), err)
		}
	})
}

// fuzzBound is what a decoder may allocate for an input of n bytes: a fixed amount and a multiple of n.
func fuzzBound(n int, times uint64) uint64 { return 8<<20 + times*uint64(n) }

// FuzzPprof decodes, splits, merges and draws a pprof: whatever it is, the work and the memory stay a multiple of
// its size, and so do the parts and the tree.
func FuzzPprof(f *testing.F) {
	f.Add(testPprof(1, map[string]int64{"main;work;spin": 3, "main;idle": 1}))
	f.Add(twoTypePprof())
	f.Add(bombPprofT(64, 64))
	f.Add(deepPprofT(64, 64))
	f.Add(gzipBombT(1000))
	var heap bytes.Buffer
	pprof.Lookup("heap").WriteTo(&heap, 0)
	f.Add(heap.Bytes())
	f.Fuzz(func(t *testing.T, in []byte) {
		raw, err := gunzipPprof(in, 1<<20)
		if err != nil {
			return
		}
		boundedT(t, "pprof", fuzzBound(len(raw), 1024), 5*time.Second, func() {
			p, err := decodePprof(raw)
			if err != nil {
				return
			}
			parts, err := splitProfile(raw)
			n := 0
			for _, pt := range parts {
				n += len(pt.data)
			}
			if err == nil && n > (len(p.sampleType)+1)*(len(raw)+1024) {
				t.Errorf("%d bytes split into %d", len(raw), n)
			}
			if m, err := mergeProfiles([][]byte{raw, raw}); err == nil && len(m) > 2*len(raw)+1024 {
				t.Errorf("%d bytes merged into %d", len(raw), len(m))
			}
			root, err := flameTree(raw, 16384)
			if err != nil {
				t.Fatal(err)
			}
			nodes, depth := flameShape(root)
			if depth > flameMaxDepth+1 || nodes > 2*16384+2 {
				t.Errorf("a tree of %d nodes, %d deep", nodes, depth)
			}
			flameJSON(root, false)
			flamebearer(root, true)
			flameTreeBytes(root)
		})
	})
}

// FuzzJFR reads a recording (and the bytes as Pyroscope's labels), with a small stack so runaway recursion fails at
// once.
func FuzzJFR(f *testing.F) {
	f.Add(jfrRecordingT(1e18))
	f.Add(gzipPprof(jfrRecordingT(1e18)))
	f.Add(jfrSelfRefT())
	f.Add(jfrEmptyArraysT(1024))
	f.Add(jfrHugeMetaT())
	f.Add(jfrLabelsT())
	f.Fuzz(func(t *testing.T, in []byte) {
		raw, err := gunzipPprof(in, 1<<20)
		if err != nil {
			return
		}
		defer debug.SetMaxStack(debug.SetMaxStack(64 << 20))
		boundedT(t, "JFR", fuzzBound(len(raw), 256), 5*time.Second, func() {
			jfrProfiles(raw, nil, "", 1e7)
			jfrContexts(raw)
		})
	})
}

// FuzzOTLPProfiles decodes an ExportProfilesServiceRequest, protobuf and JSON.
func FuzzOTLPProfiles(f *testing.F) {
	f.Add(otlpProfilesProtoT(), true)
	f.Add([]byte(otlpProfilesJSONT), false)
	f.Add(otlpStackT(100, 100), true)
	f.Fuzz(func(t *testing.T, in []byte, proto bool) {
		boundedT(t, "OTLP profiles", fuzzBound(len(in), 1024), 5*time.Second, func() {
			otlpProfiles(in, proto, 1<<20)
		})
	})
}

// FuzzPyroscope decodes Pyroscope's pushes, protobuf and JSON, and folded stacks.
func FuzzPyroscope(f *testing.F) {
	var push profPB
	push.msg(1, func(s *profPB) {
		s.msg(1, func(l *profPB) { l.str(1, "service_name"); l.str(2, "api") })
		s.msg(1, func(l *profPB) { l.str(1, "__delta__"); l.str(2, "false") })
		s.msg(2, func(r *profPB) { r.bytes(1, allocPprof(100, 40)) })
		s.msg(2, func(r *profPB) { r.bytes(1, gzipPprof(testPprof(1, map[string]int64{"main;work": 4}))) })
	})
	f.Add([]byte(push), true)
	f.Add([]byte(`{"series":[{"labels":[{"name":"service_name","value":"js"}],"samples":[{"rawProfile":"`+
		base64.StdEncoding.EncodeToString(testPprof(1, map[string]int64{"a;b": 1}))+`"}]}]}`), false)
	f.Add([]byte("main;work;spin 120\nmain;idle 3\n"), false)
	f.Fuzz(func(t *testing.T, in []byte, proto bool) {
		boundedT(t, "pyroscope", fuzzBound(len(in), 1024), 5*time.Second, func() {
			pyroscopePushBody(in, proto, newProfileBases().baser(), 1<<20)
			foldedPprof(in, pyroscopeSuffixes["cpu"], 1, 0, 0, 0)
		})
	})
}
