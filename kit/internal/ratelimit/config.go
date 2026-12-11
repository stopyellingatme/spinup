package ratelimit

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ParseReplicas reads the process count. An unset variable means one process.
func ParseReplicas(lookup func(string) (string, bool)) (int, error) {
	raw, set := lookup("SPINUP_API_REPLICAS")
	if !set {
		return 1, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > 64 {
		return 0, fmt.Errorf("cannot read SPINUP_API_REPLICAS %q: the count must be an integer from 1 to 64\nTry: set SPINUP_API_REPLICAS to the number of API processes, from 1 to 64", raw)
	}
	return n, nil
}

// ParseSpec reads "off" or "burst=<n>,every=<duration>". Each key is optional.
func ParseSpec(s string) (Limit, error) {
	var l Limit
	s = strings.TrimSpace(s)
	if s == "" {
		return l, nil
	}
	if strings.EqualFold(s, "off") {
		return Limit{Off: true}, nil
	}
	for part := range strings.SplitSeq(s, ",") {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		key, value = strings.ToLower(strings.TrimSpace(key)), strings.TrimSpace(value)
		switch {
		case !ok:
			return l, errors.New("use off or burst=<n>,every=<duration>")
		case key == "burst" && l.Burst == 0:
			n, err := strconv.Atoi(value)
			if err != nil {
				return l, errors.New("burst must be a whole number")
			}
			l.Burst = n
			if n < 1 || n > MaxBurst {
				return l, fmt.Errorf("burst must be 1 to %d", MaxBurst)
			}
		case key == "every" && l.Every == 0:
			d, err := time.ParseDuration(value)
			if err != nil {
				return l, errors.New("every must be a duration such as 3s")
			}
			l.Every = d
			if d < MinEvery || d > MaxEvery {
				return l, fmt.Errorf("every must be %s to %s", MinEvery, MaxEvery)
			}
		default:
			return l, fmt.Errorf("the key %q is unknown or repeated", key)
		}
	}
	return l, nil
}
