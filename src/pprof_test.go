package unidash

import (
	"bytes"
	"encoding/json"
	"maps"
	"runtime"
	"runtime/pprof"
	"slices"
	"strings"
	"testing"
	"time"
)

// testPprof builds a one-type CPU profile from stacks ("main;work;spin", root first) and their values.
func testPprof(t0 int64, stacks map[string]int64) []byte {
	b := newPprofBuilder(false)
	b.sampleType("cpu", "nanoseconds")
	b.p.periodType = pprofType{b.str("cpu"), b.str("nanoseconds")}
	b.p.period, b.p.timeNanos, b.p.durationNanos = 10_000_000, t0, 10e9
	for _, st := range slices.Sorted(maps.Keys(stacks)) {
		frames := strings.Split(st, ";")
		var locs []uint64
		for i := len(frames) - 1; i >= 0; i-- {
			f := b.function(frames[i], frames[i], "main.go", 1)
			locs = append(locs, b.location(0, 0, []pprofLine{{f, int64(10 + i), 0}}, false))
		}
		b.sample(locs, []int64{stacks[st]}, nil)
	}
	return b.profile().encode()
}

// stacksOf reads a profile back as stack → value, for its default sample type.
func stacksOf(t *testing.T, raw []byte) map[string]int64 {
	t.Helper()
	p, err := decodePprof(raw)
	if err != nil {
		t.Fatal(err)
	}
	vi := p.valueIndex()
	out := map[string]int64{}
	for _, s := range p.samples {
		var frames []string
		for i := len(s.locs) - 1; i >= 0; i-- {
			l := p.locations[p.locAt[s.locs[i]]]
			for j := len(l.lines) - 1; j >= 0; j-- {
				frames = append(frames, p.strs[p.functions[p.funcAt[l.lines[j].function]].name])
			}
		}
		out[strings.Join(frames, ";")] += s.values[vi]
	}
	return out
}

func TestPprofRealProfiles(t *testing.T) {
	t.Parallel()
	var keep [][]byte
	for i := range 1000 {
		keep = append(keep, make([]byte, 1024+i))
	}
	runtime.GC()
	var heap bytes.Buffer
	if err := pprof.Lookup("heap").WriteTo(&heap, 0); err != nil {
		t.Fatal(err)
	}
	runtime.KeepAlive(keep)
	p, err := decodePprof(heap.Bytes()) // gzipped, as Go writes it
	if err != nil {
		t.Fatal(err)
	}
	if len(p.sampleType) != 4 || len(p.samples) == 0 || p.name() != "memory" {
		t.Fatalf("heap: %d sample types, %d samples, name %s", len(p.sampleType), len(p.samples), p.name())
	}
	again, err := decodePprof(p.encode())
	if err != nil || again.total() != p.total() || len(again.samples) != len(p.samples) {
		t.Fatalf("encoded again: %v, total %d want %d", err, again.total(), p.total())
	}
	parts, err := splitProfile(heap.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, part := range parts {
		ids = append(ids, part.typeID)
	}
	if !slices.Contains(ids, "memory:alloc_space:bytes:space:bytes") || !slices.Contains(ids, "memory:alloc_objects:count:space:bytes") {
		t.Fatalf("heap's types: %v", ids)
	}
	for _, part := range parts {
		q, err := decodePprof(part.data)
		if err != nil || len(q.sampleType) != 1 {
			t.Fatalf("part %s: %v", part.typeID, err)
		}
		merged, err := mergeProfiles([][]byte{part.data, part.data})
		if err != nil {
			t.Fatal(err)
		}
		m, _ := decodePprof(merged)
		if m.total() != 2*q.total() || len(m.samples) > len(q.samples) {
			t.Fatalf("%s merged with itself: total %d (%d samples), want %d (%d)", part.typeID, m.total(), len(m.samples), 2*q.total(), len(q.samples))
		}
	}

	var cpu bytes.Buffer
	if err := pprof.StartCPUProfile(&cpu); err != nil {
		t.Skip("CPU profiling is busy:", err)
	}
	for end := time.Now().Add(300 * time.Millisecond); time.Now().Before(end); {
		keep = append(keep[:0], make([]byte, 64))
	}
	pprof.StopCPUProfile()
	parts, err = splitProfile(cpu.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	ids = ids[:0]
	for _, part := range parts {
		ids = append(ids, part.typeID)
	}
	if !slices.Contains(ids, "process_cpu:cpu:nanoseconds:cpu:nanoseconds") || !slices.Contains(ids, "process_cpu:samples:count:cpu:nanoseconds") {
		t.Fatalf("CPU's types: %v", ids)
	}
	tree, err := flameTree(cpu.Bytes(), 1000)
	if err != nil || tree.total[0] == 0 || len(tree.kids) == 0 {
		t.Fatalf("CPU's flame tree: %v, %+v", err, tree)
	}
}

func TestPprofMerge(t *testing.T) {
	a := testPprof(100e9, map[string]int64{"main;work;spin": 10, "main;idle": 5})
	b := testPprof(110e9, map[string]int64{"main;work;spin": 3, "main;work;alloc": 2})
	merged, err := mergeProfiles([][]byte{a, gzipPprof(b)})
	if err != nil {
		t.Fatal(err)
	}
	got := stacksOf(t, merged)
	want := map[string]int64{"main;work;spin": 13, "main;idle": 5, "main;work;alloc": 2}
	if len(got) != len(want) {
		t.Fatalf("merged: %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("merged: %v, want %v", got, want)
		}
	}
	p, _ := decodePprof(merged)
	if p.timeNanos != 100e9 || p.durationNanos != 20e9 || len(p.functions) != 5 || len(p.locations) != 5 {
		t.Fatalf("merged: time %d, duration %d, %d functions, %d locations", p.timeNanos, p.durationNanos, len(p.functions), len(p.locations))
	}

	other := newPprofBuilder(false)
	other.sampleType("alloc_space", "bytes")
	if _, err := mergeProfiles([][]byte{a, other.profile().encode()}); err == nil {
		t.Fatal("profiles of different types merged")
	}
	if _, err := decodePprof([]byte{0x0a, 0x05, 1}); err == nil {
		t.Fatal("a broken profile decoded")
	}
	if _, err := decodePprof(append(slices.Clone(a), 0x12, 0x02, 0x08, 0x63)); err == nil { // a sample at location 99
		t.Fatal("a sample with a missing location decoded")
	}
}

func TestPprofDelta(t *testing.T) {
	cur, _ := decodePprof(testPprof(0, map[string]int64{"main;a": 10, "main;b": 4}))
	prev, _ := decodePprof(testPprof(0, map[string]int64{"main;a": 7, "main;c": 3}))
	d, err := pprofDelta(cur, prev, []bool{true})
	if err != nil {
		t.Fatal(err)
	}
	got := stacksOf(t, d.encode())
	if len(got) != 2 || got["main;a"] != 3 || got["main;b"] != 4 {
		t.Fatalf("delta: %v", got)
	}
}

func TestFlameTree(t *testing.T) {
	a := testPprof(0, map[string]int64{"main;work;spin": 10, "main;idle": 5, "main;work": 1})
	tree, err := flameTree(a, 0)
	if err != nil {
		t.Fatal(err)
	}
	j, _ := json.Marshal(flameJSON(tree, false))
	want := `{"names":["total","main","idle","work","spin"],"nodes":[[0,0,0,16],[1,1,0,16],[2,2,5,5],[3,2,1,11],[4,3,10,10]],"total":16}`
	if string(j) != want {
		t.Fatalf("flame JSON:\n%s\nwant\n%s", j, want)
	}

	names, levels, maxSelf := flamebearer(tree, false)
	// main;idle is at x 0, main;work at 5 (0 after idle's end); spin at 5 under work.
	if strings.Join(names, ",") != "total,main,idle,work,spin" || maxSelf != 10 || len(levels) != 4 ||
		!slices.Equal(levels[2], []int64{0, 5, 5, 2, 0, 11, 1, 3}) || !slices.Equal(levels[3], []int64{5, 10, 10, 4}) {
		t.Fatalf("flamebearer: %v %v %d", names, levels, maxSelf)
	}

	small, _ := flameTree(a, 3) // main, work and spin kept; idle becomes other
	j, _ = json.Marshal(flameJSON(small, false))
	if !strings.Contains(string(j), `"other"`) || small.total[0] != 16 {
		t.Fatalf("cut tree: %s", j)
	}

	b := testPprof(0, map[string]int64{"main;work;spin": 4, "main;new": 2})
	diff, err := flameDiff(a, b, 0)
	if err != nil {
		t.Fatal(err)
	}
	j, _ = json.Marshal(flameJSON(diff, true))
	want = `{"diff":true,"names":["total","main","idle","new","work","spin"],"nodes":[[0,0,0,16,0,6],[1,1,0,16,0,6],[2,2,5,5,0,0],[3,2,0,0,2,2],[4,2,1,11,0,4],[5,3,10,10,4,4]],"total":16,"total2":6}`
	if string(j) != want {
		t.Fatalf("diff JSON:\n%s\nwant\n%s", j, want)
	}
	_, levels, _ = flamebearer(diff, true)
	if !slices.Equal(levels[2], []int64{0, 5, 5, 0, 0, 0, 2, 0, 0, 0, 0, 2, 2, 3, 0, 11, 1, 0, 4, 0, 4}) {
		t.Fatalf("diff flamebearer level 2: %v", levels[2])
	}
}
