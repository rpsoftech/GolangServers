package agent

// Connected reports whether a hub session is up: the hello is queued and
// events go out live instead of into the offline backlog. Used by the
// end-to-end test to know when an outage has been noticed.
func (a *Agent) Connected() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.out != nil
}
