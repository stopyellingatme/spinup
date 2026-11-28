// spin runs a fixed integer loop and prints its wall time in milliseconds.
// cores.sh uses it to compare the speed of the vCPUs of the Docker VM.
package main

import (
	"fmt"
	"time"
)

func main() {
	start := time.Now()
	var x uint64 = 88172645463325252
	for i := 0; i < 400_000_000; i++ {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
	}
	if x == 0 {
		fmt.Println("0")
		return
	}
	fmt.Printf("%.1f\n", float64(time.Since(start).Microseconds())/1000)
}
