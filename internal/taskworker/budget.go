package taskworker

import "sync"

// Reservations are nonblocking. A waiting host never ties up a target
// goroutine or the global connection budget. DB admission remains authoritative
// across processes, including other kinds of work on the same server.
type budget struct {
	mu     sync.Mutex
	active int
	hosts  map[string]int
	files  map[string]int
}

func (b *budget) reserve(host string, file bool) (func(), bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active >= 32 || b.hosts[host] >= 4 || file && b.files[host] >= 2 {
		return nil, false
	}
	if b.hosts == nil {
		b.hosts = map[string]int{}
		b.files = map[string]int{}
	}
	b.active++
	b.hosts[host]++
	if file {
		b.files[host]++
	}
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.active--
		b.hosts[host]--
		if b.hosts[host] == 0 {
			delete(b.hosts, host)
		}
		if file {
			b.files[host]--
			if b.files[host] == 0 {
				delete(b.files, host)
			}
		}
	}, true
}
