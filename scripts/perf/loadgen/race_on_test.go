//go:build race

package main

// raceEnabled is true when the race detector is on. The race detector slows the
// dispatcher several times, so the timing test of the dispatcher skips.
const raceEnabled = true
