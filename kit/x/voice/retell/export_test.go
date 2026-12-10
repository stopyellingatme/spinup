package retell

import "github.com/stopyellingatme/spinup/kit/httpc"

// NoWait makes the tries of a read follow each other with no wait.
func NoWait() Option { return withBackoff(httpc.Backoff{Rand: func() float64 { return 0 }}) }
