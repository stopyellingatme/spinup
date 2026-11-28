// Command calib measures and checks the CPUs of a container (issue 82).
//
// It is a static program for the framework benchmark. The harness bind-mounts it into
// a container that is pinned to one vCPU or more. It has three modes:
//
//	loop  runs a fixed integer loop of about one second, several times, and prints each wall time.
//	info  prints the CPU count that the process sees and the effective cpuset of the cgroup.
//	burn  runs busy threads for a fixed time and prints the CPU time that the cgroup billed.
//
// Every mode prints one line of JSON. The program uses the standard library only.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// loopIterations is the size of the fixed loop. It takes about 0.8 seconds on an Apple M1 Max.
const loopIterations = 400_000_000

// spin runs the fixed integer loop and returns its wall time in milliseconds.
func spin() float64 {
	start := time.Now()
	var x uint64 = 88172645463325252
	for i := 0; i < loopIterations; i++ {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
	}
	if x == 0 { // never true: it keeps the compiler from removing the loop
		runtime.Gosched()
	}
	return float64(time.Since(start).Microseconds()) / 1000
}

// cpuUsage reads usage_usec from the cpu.stat file of the cgroup of this container.
func cpuUsage(root string) (int64, error) {
	data, err := os.ReadFile(root + "/cpu.stat")
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(line, "usage_usec "); ok {
			return strconv.ParseInt(strings.TrimSpace(rest), 10, 64)
		}
	}
	return 0, fmt.Errorf("no usage_usec line in %s/cpu.stat", root)
}

// readTrim returns the trimmed content of a file, or an empty string when the file is absent.
func readTrim(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// burn runs the given number of busy threads for the duration and returns the result.
func burn(root string, threads int, duration time.Duration) (map[string]any, error) {
	before, err := cpuUsage(root)
	if err != nil {
		return nil, err
	}
	runtime.GOMAXPROCS(threads)
	start := time.Now()
	deadline := start.Add(duration)
	var wg sync.WaitGroup
	for i := 0; i < threads; i++ {
		wg.Add(1)
		go func(seed uint64) {
			defer wg.Done()
			runtime.LockOSThread()
			x := seed
			for time.Now().Before(deadline) {
				for j := 0; j < 1_000_000; j++ {
					x ^= x << 13
					x ^= x >> 7
					x ^= x << 17
				}
			}
			if x == 0 { // never true: it keeps the compiler from removing the loop
				runtime.Gosched()
			}
		}(uint64(i) + 88172645463325252)
	}
	wg.Wait()
	end := time.Now()
	after, err := cpuUsage(root)
	if err != nil {
		return nil, err
	}
	wall := end.Sub(start).Microseconds()
	cpu := after - before
	return map[string]any{
		"threads":    threads,
		"start_ns":   start.UnixNano(),
		"end_ns":     end.UnixNano(),
		"wall_us":    wall,
		"cpu_usec":   cpu,
		"cores_used": float64(cpu) / float64(wall),
	}, nil
}

func main() {
	mode := flag.String("mode", "loop", "loop, info, or burn")
	runs := flag.Int("runs", 5, "number of loop runs (mode loop)")
	threads := flag.Int("threads", 4, "number of busy threads (mode burn)")
	duration := flag.Duration("d", 3*time.Second, "burn time (mode burn)")
	root := flag.String("cgroup", "/sys/fs/cgroup", "cgroup directory of this container")
	flag.Parse()

	out := map[string]any{"mode": *mode}
	switch *mode {
	case "loop":
		ms := make([]float64, 0, *runs)
		for i := 0; i < *runs; i++ {
			ms = append(ms, spin())
		}
		out["ms"] = ms
	case "info", "burn":
		out["nproc"] = runtime.NumCPU()
		out["cpuset"] = readTrim(*root + "/cpuset.cpus.effective")
		out["cpu_max"] = readTrim(*root + "/cpu.max")
		if *mode == "burn" {
			result, err := burn(*root, *threads, *duration)
			if err != nil {
				fmt.Fprintf(os.Stderr, "calib: burn failed: %v\nTry: run it in a container with a cgroup v2 mount at %s\n", err, *root)
				os.Exit(1)
			}
			for key, value := range result {
				out[key] = value
			}
		}
	default:
		fmt.Fprintf(os.Stderr, "calib: unknown mode %q\nTry: use -mode loop, info, or burn\n", *mode)
		os.Exit(2)
	}
	line, err := json.Marshal(out)
	if err != nil {
		fmt.Fprintf(os.Stderr, "calib: cannot encode the result: %v\nTry: report this error\n", err)
		os.Exit(1)
	}
	fmt.Println(string(line))
}
