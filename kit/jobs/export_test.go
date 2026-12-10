package jobs

// SetAfterFanOutCommit sets a hook that the fan-out job of w runs after its
// commit. The error of the hook becomes the error of the job function.
func SetAfterFanOutCommit(w *Worker, f func() error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.afterFanOutCommit = f
}
