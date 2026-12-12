package transport

import (
	"context"
	"sync"
)

// Limits bounds concurrent sessions across interactive probes and background jobs.
// Its zero value is ready to use. Worker admission stays nonblocking.
type Limits struct {
	mu           sync.Mutex
	active       int
	hosts, files map[string]int
	changed      chan struct{}
}

func (l *Limits) acquire(host string, file bool) (func(), <-chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.changed == nil {
		l.changed = make(chan struct{})
		l.hosts = map[string]int{}
		l.files = map[string]int{}
	}
	if l.active >= 32 || l.hosts[host] >= 4 || file && l.files[host] >= 2 {
		return nil, l.changed
	}
	l.active++
	l.hosts[host]++
	if file {
		l.files[host]++
	}
	return sync.OnceFunc(func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.active--
		l.hosts[host]--
		if l.hosts[host] == 0 {
			delete(l.hosts, host)
		}
		if file {
			l.files[host]--
			if l.files[host] == 0 {
				delete(l.files, host)
			}
		}
		close(l.changed)
		l.changed = make(chan struct{})
	}), nil
}
func (l *Limits) TryAcquire(host string, file bool) (func(), bool) {
	release, _ := l.acquire(host, file)
	return release, release != nil
}
func (l *Limits) Acquire(ctx context.Context, host string, file bool) (func(), error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		release, changed := l.acquire(host, file)
		if release != nil {
			return release, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-changed:
		}
	}
}
