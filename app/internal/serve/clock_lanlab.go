//go:build lanlab

package serve

import "time"

// AdvanceLabClock is only linked into the opt-in LAN integration build.
// It affects this temporary server, never the host clock or other processes.
func (s *Server) AdvanceLabClock(by time.Duration) {
	s.setClock(func() time.Time { return time.Now().Add(by) })
}
