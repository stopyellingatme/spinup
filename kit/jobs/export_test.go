package jobs

import "time"

// SetAfterFanOutCommit sets a hook that the fan-out job of w runs after its
// commit. The error of the hook becomes the error of the job function.
func SetAfterFanOutCommit(w *Worker, f func() error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.afterFanOutCommit = f
}

// SetCalendarTimers turns the River timers of the calendar schedules of w on or
// off. With the timers off, only InsertDue inserts the jobs of the schedules.
// Call it before Start.
func SetCalendarTimers(w *Worker, on bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.noCalendarTimers = !on
}

// RetentionTimes returns the three retention times that config.river sets:
// completed, cancelled, and discarded.
func RetentionTimes() (completed, cancelled, discarded time.Duration) {
	rc := newConfig(nil).river()
	return rc.CompletedJobRetentionPeriod, rc.CancelledJobRetentionPeriod, rc.DiscardedJobRetentionPeriod
}
