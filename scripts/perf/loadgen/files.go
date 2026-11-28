package main

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Expectation is the expected answer for one cookie: the status, the body length in bytes,
// and the CRC-32 (IEEE) of the body.
type Expectation struct {
	Status int
	Length int64
	CRC    uint32
}

// readLines returns the lines of a file without the empty lines and the lines that start
// with "#". It removes a trailing CR, so a file with CRLF endings also works.
func readLines(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("loadgen: cannot read %s: %w\nTry: check that the file exists and that you can read it", path, err)
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		lines = append(lines, line)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("loadgen: cannot read %s: %w\nTry: check that the file is a text file with one line for each entry", path, err)
	}
	return lines, nil
}

// ReadCookieFile reads the file of -cookie-file: one session for each line. Each line is
// the full value of a Cookie header, for example "spinup_session=abc". The function ignores
// empty lines and lines that start with "#".
func ReadCookieFile(path string) ([]string, error) {
	lines, err := readLines(path)
	if err != nil {
		return nil, err
	}
	if len(lines) == 0 {
		return nil, fmt.Errorf("loadgen: the cookie file %s has no cookie line\nTry: write one Cookie header value for each line, for example spinup_session=abc", path)
	}
	for i, line := range lines {
		if strings.ContainsAny(line, "\r\n\x00") {
			return nil, fmt.Errorf("loadgen: cookie line %d of %s has a control character\nTry: write the value of one Cookie header for each line", i+1, path)
		}
	}
	return lines, nil
}

// ReadExpectFile reads the file of -expect-file: one line for each cookie, in the order of
// the cookie file. A line is "<status> <body length> <CRC-32 as 8 lowercase hex digits>".
// The function ignores empty lines and lines that start with "#".
func ReadExpectFile(path string) ([]Expectation, error) {
	lines, err := readLines(path)
	if err != nil {
		return nil, err
	}
	out := make([]Expectation, 0, len(lines))
	for i, line := range lines {
		f := strings.Fields(line)
		status, e1 := strconv.Atoi(firstOr(f, 0))
		length, e2 := strconv.ParseInt(firstOr(f, 1), 10, 64)
		crc, e3 := strconv.ParseUint(firstOr(f, 2), 16, 32)
		if len(f) != 3 || e1 != nil || e2 != nil || e3 != nil || length < 0 || len(f[2]) != 8 || f[2] != strings.ToLower(f[2]) {
			return nil, fmt.Errorf("loadgen: expect line %d of %s is %q, and it is not '<status> <length> <crc32 hex>'\nTry: write a line such as: 200 1532 1a2b3c4d", i+1, path, line)
		}
		out = append(out, Expectation{Status: status, Length: length, CRC: uint32(crc)})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("loadgen: the expect file %s has no line\nTry: write one line for each cookie, such as: 200 1532 1a2b3c4d", path)
	}
	return out, nil
}

func firstOr(f []string, i int) string {
	if i < len(f) {
		return f[i]
	}
	return ""
}
