package sse

// audienceCount is the number of audiences h holds.
func audienceCount(h *Hub) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.audiences)
}

// ringBytes is the byte sum grant's audience's ring charges.
func ringBytes(h *Hub, grant Scope) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.audienceLocked(grant, h.cfg.now()).ring.bytes
}

// sweepArmed reports whether h holds a retirement timer.
func sweepArmed(h *Hub) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sweep != nil
}

// audienceOf returns grant's audience, creating it as Position does.
func audienceOf(h *Hub, grant Scope) *audience {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.observeLocked(grant, h.cfg.now())
}
