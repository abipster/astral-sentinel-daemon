package dispatch

// TrackedKeys returns how many dedup entries d holds.
func TrackedKeys(d *Dispatcher) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.sent)
}
