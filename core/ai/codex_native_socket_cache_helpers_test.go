package ai

import "encoding/json"

// forget clears the sticky SSE fallback for one session.
func (p *codexTransportPolicy) forget(session string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.fallback, session)
}

// withoutKey drops one top-level key from a recorded Pi result whose value Go
// no longer produces (the Codex WebSocket debug counters).
func withoutKey(raw json.RawMessage, key string) json.RawMessage {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw
	}
	delete(fields, key)
	encoded, _ := json.Marshal(fields)
	return encoded
}

// closeSessions releases cached sockets for one session, or all sessions when
// session is empty. Tests use it to leave no socket behind.
func (c *codexSocketCache) closeSessions(session string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, key := range append([]codexSocketKey(nil), c.order...) {
		entry := c.entries[key]
		if session != "" && key.session != session {
			continue
		}
		if entry.stopIdle != nil {
			entry.stopIdle()
			entry.stopIdle = nil
		}
		entry.socket.closeSilently("debug_close")
		c.remove(key, entry)
	}
}
