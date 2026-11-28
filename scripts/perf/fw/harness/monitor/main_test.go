package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseProcStat(t *testing.T) {
	text := "cpu  1 2 3 4 5 6 7 8 0 0\ncpu0 10 0 30 400 5 6 7 0 0 0\ncpu1 11 0 31 401 5 6 8 0 0 0\nintr 5\n"
	got := parseProcStat(text)
	if len(got) != 2 {
		t.Fatalf("got %d rows, want 2 (the total row is skipped)", len(got))
	}
	if got["0"]["system"] != 30 || got["1"]["softirq"] != 8 || got["0"]["irq"] != 6 {
		t.Fatalf("wrong values: %v", got)
	}
}

func TestParseKeyed(t *testing.T) {
	got := parseKeyed("usage_usec 120\nuser_usec 100\nnr_throttled 0\nbad line here\n", nil)
	if got["usage_usec"] != 120 || got["nr_throttled"] != 0 || len(got) != 3 {
		t.Fatalf("wrong values: %v", got)
	}
	only := parseKeyed("anon 5\nfile 9\nslab 3\n", func(key string) bool { return memStatKeys[key] })
	if len(only) != 2 || only["anon"] != 5 {
		t.Fatalf("filter failed: %v", only)
	}
}

func TestContainerID(t *testing.T) {
	id := strings.Repeat("ab", 32)
	if containerID("/hcg/docker/"+id) != id || containerID("/x/docker-"+id+".scope") != id {
		t.Fatal("id not found")
	}
	if containerID("/hcg/docker/buildkit") != "" {
		t.Fatal("a non-container directory must not count")
	}
}

func TestSampleReadsFakeCgroup(t *testing.T) {
	root := t.TempDir()
	id := strings.Repeat("cd", 32)
	dir := filepath.Join(root, "docker", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"cpu.stat":              "usage_usec 500\nuser_usec 300\nsystem_usec 200\n",
		"memory.current":        "4096\n",
		"memory.stat":           "anon 1000\nfile 2000\n",
		"cpuset.cpus.effective": "2-3\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	proc := filepath.Join(root, "stat")
	if err := os.WriteFile(proc, []byte("cpu0 1 0 2 3 0 0 0 0 0 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := sample(root, proc, map[string]int64{id: 9000})
	c := s.Cg[id]
	if c == nil || c.CPU["usage_usec"] != 500 || *c.MemCurrent != 4096 || c.Cpuset != "2-3" {
		t.Fatalf("wrong container: %+v", c)
	}
	if c.MemPeak != nil {
		t.Fatal("memory.peak is absent, so MemPeak must be nil")
	}
	if c.MemMax == nil || *c.MemMax != 9000 || s.Stat["0"]["system"] != 2 || s.TimeNS == 0 {
		t.Fatalf("wrong sample: %+v", s)
	}
}
