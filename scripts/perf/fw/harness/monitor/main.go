// Command monitor reads the cgroup files of all containers and the CPU counters of the VM (issue 82).
//
// It is a static program. The harness starts it in a container that has these properties:
// it is pinned to the system vCPUs, it uses --cgroupns=host, and it mounts /sys/fs/cgroup
// read-only at /hcg. It has three modes:
//
//	snapshot  prints one sample as one line of JSON.
//	run       prints one sample for each interval, until the container stops.
//	probe     calls a URL with a new connection every few milliseconds until it answers 200.
//
// A sample holds the time (the VM clock in nanoseconds, the same clock as the load generator),
// the files cpu.stat, memory.current, memory.peak, memory.stat, and cpuset.cpus.effective of
// each container, and the lines cpuN of /proc/stat (user, system, irq, and softirq for each vCPU).
// The run mode also samples memory.current every 100 ms. It reports the maximum as mem_max_sampled,
// so a kernel without memory.peak still gives a peak.
// The program never starts a process in another container. It uses the standard library only.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Container holds the values of the cgroup files of one container.
type Container struct {
	CPU        map[string]int64 `json:"cpu"`
	MemCurrent *int64           `json:"mem_current"`
	MemPeak    *int64           `json:"mem_peak"`
	MemStat    map[string]int64 `json:"mem_stat"`
	MemMax     *int64           `json:"mem_max_sampled,omitempty"`
	Cpuset     string           `json:"cpuset"`
}

// Sample is one reading of all containers and of /proc/stat.
type Sample struct {
	TimeNS int64                       `json:"t_ns"`
	Cg     map[string]*Container       `json:"cg"`
	Stat   map[string]map[string]int64 `json:"stat"`
}

// statFields are the columns of a cpuN line of /proc/stat.
var statFields = []string{"user", "nice", "system", "idle", "iowait", "irq", "softirq", "steal"}

// memStatKeys are the keys of memory.stat that the harness needs.
var memStatKeys = map[string]bool{"anon": true, "shmem": true, "file": true}

// parseKeyed parses lines of "key value". It keeps the keys that the filter accepts.
func parseKeyed(text string, accept func(string) bool) map[string]int64 {
	out := map[string]int64{}
	for _, line := range strings.Split(text, "\n") {
		parts := strings.Fields(line)
		if len(parts) != 2 || (accept != nil && !accept(parts[0])) {
			continue
		}
		if value, err := strconv.ParseInt(parts[1], 10, 64); err == nil {
			out[parts[0]] = value
		}
	}
	return out
}

// parseProcStat parses the cpuN lines of the content of /proc/stat.
func parseProcStat(text string) map[string]map[string]int64 {
	out := map[string]map[string]int64{}
	for _, line := range strings.Split(text, "\n") {
		parts := strings.Fields(line)
		if len(parts) < 9 || !strings.HasPrefix(parts[0], "cpu") || parts[0] == "cpu" {
			continue
		}
		row := map[string]int64{}
		for i, name := range statFields {
			if value, err := strconv.ParseInt(parts[i+1], 10, 64); err == nil {
				row[name] = value
			}
		}
		out[strings.TrimPrefix(parts[0], "cpu")] = row
	}
	return out
}

// containerID returns the container id of a cgroup directory name, or an empty string.
func containerID(dir string) string {
	name := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(dir), "docker-"), ".scope")
	if len(name) != 64 {
		return ""
	}
	return name
}

// readInt reads one integer from a file. It returns nil when the file is absent.
func readInt(path string) *int64 {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	value, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return nil
	}
	return &value
}

// readText reads a file as text, or returns an empty string.
func readText(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(data)
}

// cgroupDirs lists the cgroup directories of the containers below the root.
func cgroupDirs(root string) map[string]string {
	out := map[string]string{}
	for _, pattern := range []string{"docker/*", "system.slice/docker-*.scope"} {
		matches, _ := filepath.Glob(filepath.Join(root, pattern))
		for _, dir := range matches {
			if id := containerID(dir); id != "" {
				out[id] = dir
			}
		}
	}
	return out
}

// readContainer reads the files of one cgroup directory.
func readContainer(dir string) *Container {
	return &Container{
		CPU:        parseKeyed(readText(filepath.Join(dir, "cpu.stat")), nil),
		MemCurrent: readInt(filepath.Join(dir, "memory.current")),
		MemPeak:    readInt(filepath.Join(dir, "memory.peak")),
		MemStat:    parseKeyed(readText(filepath.Join(dir, "memory.stat")), func(key string) bool { return memStatKeys[key] }),
		Cpuset:     strings.TrimSpace(readText(filepath.Join(dir, "cpuset.cpus.effective"))),
	}
}

// sample reads all containers and /proc/stat. The time is taken after the cgroup reads.
func sample(root, procStat string, maxMem map[string]int64) *Sample {
	s := &Sample{Cg: map[string]*Container{}}
	for id, dir := range cgroupDirs(root) {
		c := readContainer(dir)
		if peak, ok := maxMem[id]; ok {
			value := peak
			c.MemMax = &value
		}
		s.Cg[id] = c
	}
	s.Stat = parseProcStat(readText(procStat))
	s.TimeNS = time.Now().UnixNano()
	return s
}

func emit(w *bufio.Writer, s *Sample) {
	line, err := json.Marshal(s)
	if err != nil {
		fmt.Fprintf(os.Stderr, "monitor: cannot encode a sample: %v\nTry: report this error\n", err)
		return
	}
	_, err = w.Write(append(line, '\n'))
	if err == nil {
		err = w.Flush()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "monitor: cannot write a sample: %v\nTry: check that the container log driver works\n", err)
	}
}

// run prints a sample for each interval. A faster ticker keeps the maximum of memory.current.
func run(root, procStat string, interval, peak time.Duration) {
	w := bufio.NewWriter(os.Stdout)
	maxMem := map[string]int64{}
	fast := time.NewTicker(peak)
	slow := time.NewTicker(interval)
	for {
		select {
		case <-fast.C:
			for id, dir := range cgroupDirs(root) {
				if value := readInt(filepath.Join(dir, "memory.current")); value != nil && *value > maxMem[id] {
					maxMem[id] = *value
				}
			}
		case <-slow.C:
			emit(w, sample(root, procStat, maxMem))
			maxMem = map[string]int64{}
		}
	}
}

// probe calls the URL with a new connection each time until it answers 200.
func probe(url string, interval, timeout time.Duration) int {
	client := &http.Client{
		Timeout:   500 * time.Millisecond,
		Transport: &http.Transport{DisableKeepAlives: true},
	}
	start := time.Now()
	attempts := 0
	for time.Since(start) < timeout {
		attempts++
		request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
		if err != nil {
			fmt.Fprintf(os.Stderr, "monitor: bad URL %q: %v\nTry: use a full URL such as http://fwbench-app:8080/healthz\n", url, err)
			return 2
		}
		response, err := client.Do(request)
		if err == nil {
			response.Body.Close()
			if response.StatusCode == http.StatusOK {
				fmt.Printf("{\"first_200_ns\":%d,\"attempts\":%d}\n", time.Now().UnixNano(), attempts)
				return 0
			}
		}
		time.Sleep(interval)
	}
	fmt.Fprintf(os.Stderr, "monitor: no 200 from %s after %s and %d attempts\nTry: check that the app container runs and that the URL uses its network name\n", url, timeout, attempts)
	return 1
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "monitor: no mode\nTry: monitor snapshot, monitor run, or monitor probe -url URL")
		os.Exit(2)
	}
	mode := os.Args[1]
	flags := flag.NewFlagSet(mode, flag.ExitOnError)
	root := flags.String("root", "/hcg", "mount point of the host /sys/fs/cgroup")
	procStat := flags.String("proc-stat", "/proc/stat", "path of the CPU counters")
	interval := flags.Duration("interval", time.Second, "time between samples (mode run) or between calls (mode probe)")
	peak := flags.Duration("peak", 100*time.Millisecond, "time between memory.current reads (mode run)")
	url := flags.String("url", "", "URL to call (mode probe)")
	timeout := flags.Duration("timeout", time.Minute, "time limit (mode probe)")
	_ = flags.Parse(os.Args[2:]) // ExitOnError exits on a bad flag
	switch mode {
	case "snapshot":
		emit(bufio.NewWriter(os.Stdout), sample(*root, *procStat, nil))
	case "run":
		run(*root, *procStat, *interval, *peak)
	case "probe":
		if *url == "" {
			fmt.Fprintln(os.Stderr, "monitor: probe has no URL\nTry: monitor probe -url http://fwbench-app:8080/healthz -interval 2ms")
			os.Exit(2)
		}
		os.Exit(probe(*url, *interval, *timeout))
	default:
		fmt.Fprintf(os.Stderr, "monitor: unknown mode %q\nTry: use snapshot, run, or probe\n", mode)
		os.Exit(2)
	}
}
