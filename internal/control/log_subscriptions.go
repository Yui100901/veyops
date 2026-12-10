package control

import (
	"sync"
	"time"
)

// Each distinct filtered window is polled once per interval while it has readers.
// Only response data is shared; session and resource authorization are per request.
type logSubscriptions struct {
	mu      sync.Mutex
	windows map[string]*liveLogWindow
}
type liveLogWindow struct {
	subscribers int
	mu          sync.Mutex
	expires     time.Time
	data        string
}

func (s *logSubscriptions) subscribe(key string) (*liveLogWindow, func()) {
	s.mu.Lock()
	if s.windows == nil {
		s.windows = map[string]*liveLogWindow{}
	}
	w := s.windows[key]
	if w == nil {
		w = &liveLogWindow{}
		s.windows[key] = w
	}
	w.subscribers++
	s.mu.Unlock()
	return w, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		w.subscribers--
		if w.subscribers == 0 {
			delete(s.windows, key)
		}
	}
}
func (w *liveLogWindow) read(at time.Time, interval time.Duration, fetch func() (object, error)) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if at.Before(w.expires) {
		return w.data, nil
	}
	value, e := fetch()
	if e != nil {
		return "", e
	}
	w.data = encode(value)
	w.expires = at.Add(interval)
	return w.data, nil
}
