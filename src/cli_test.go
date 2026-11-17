package unidash

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestPprofFlag(t *testing.T) {
	for _, args := range [][]string{{"-addr", ":1", "-pprof", "127.0.0.1:6060"}, {"-pprof=127.0.0.1:6060", "-addr", ":1"}, {"--pprof", "127.0.0.1:6060", "-addr", ":1"}} {
		rest, addr := pprofFlag(args)
		if addr != "127.0.0.1:6060" || !slices.Equal(rest, []string{"-addr", ":1"}) {
			t.Errorf("%q: %q %q", args, rest, addr)
		}
	}
	if rest, addr := pprofFlag([]string{"-addr", ":1"}); addr != "" || len(rest) != 2 {
		t.Errorf("no -pprof: %q %q", rest, addr)
	}
}

func TestMemoryLimit(t *testing.T) {
	root := t.TempDir()
	write := func(path, s string) {
		os.MkdirAll(filepath.Dir(filepath.Join(root, path)), 0o755)
		os.WriteFile(filepath.Join(root, path), []byte(s), 0o644)
	}
	if n := memoryLimit(root); n != 0 {
		t.Errorf("nothing known: %d", n)
	}
	write("proc/meminfo", "MemTotal:        1000000 kB\nMemFree:  10 kB\n")
	if n := memoryLimit(root); n != 1000000<<10/100*85 {
		t.Errorf("the machine's: %d", n)
	}
	write("proc/self/cgroup", "0::/system.slice/unidash.service\n")
	write("sys/fs/cgroup/system.slice/unidash.service/memory.max", "max\n")
	if n := memoryLimit(root); n != 1000000<<10/100*85 {
		t.Errorf("a unit without a limit: %d", n)
	}
	write("sys/fs/cgroup/system.slice/unidash.service/memory.max", "104857600\n")
	if n := memoryLimit(root); n != 104857600/100*85 {
		t.Errorf("the unit's: %d", n)
	}
	write("proc/self/cgroup", "5:memory:/docker/abc\n")
	write("sys/fs/cgroup/memory/docker/abc/memory.limit_in_bytes", "209715200\n")
	if n := memoryLimit(root); n != 209715200/100*85 {
		t.Errorf("cgroup v1: %d", n)
	}
}
