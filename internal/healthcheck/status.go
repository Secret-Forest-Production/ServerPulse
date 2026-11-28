package healthcheck

import (
	"sync"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
)

// StatusHolder is a thread-safe snapshot of the engine's current state.
// The collector reads it via Status(); the engine writes it via set().
type StatusHolder struct {
	mu  sync.RWMutex
	val *pulsev1.HealthCheckStatus
}

// Status returns the latest health check status, or nil if the engine has
// not yet completed its first cycle (or is disabled).
func (h *StatusHolder) Status() *pulsev1.HealthCheckStatus {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.val
}

func (h *StatusHolder) set(s *pulsev1.HealthCheckStatus) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.val = s
}
