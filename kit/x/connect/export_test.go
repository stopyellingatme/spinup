package connect

import (
	"io"
	"time"
)

// SetRemoveHooks sets the test hooks of Remove: afterMark runs between step 1 and step 2,
// and whileLocked runs after step 2 took the account lock.
func SetRemoveHooks(s *Service, afterMark, whileLocked func()) {
	s.afterMark, s.whileLocked = afterMark, whileLocked
}

// SetRandom replaces the random source of the state and the verifier.
func SetRandom(s *Service, r io.Reader) { s.random = r }

// LockKey is the key of the account lock.
func LockKey(scope, accountID string) int64 { return lockKey(scope, accountID) }

// SetGenericClock sets the clock that reads expires_in.
func SetGenericClock(g *Generic, now func() time.Time) { g.now = now }
