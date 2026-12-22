package control

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"golang.org/x/crypto/scrypt"
	"net"
	"strings"
	"sync"
	"time"
)

const dummy = "00000000000000000000000000000000:" + "00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000"

func randomHex(size int) string { b := make([]byte, size); rand.Read(b); return hex.EncodeToString(b) }
func (a *API) derive(ctx context.Context, password, salt string) ([]byte, error) {
	select {
	case a.hashSlots <- struct{}{}:
		defer func() { <-a.hashSlots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return scrypt.Key([]byte(password), []byte(salt), 16384, 8, 1, 64)
}
func (a *API) hash(ctx context.Context, p string) (string, error) {
	salt := randomHex(16)
	v, e := a.derive(ctx, p, salt)
	return fmt.Sprintf("%s:%x", salt, v), e
}
func (a *API) matches(ctx context.Context, p, hash string) (bool, error) {
	salt, want, ok := strings.Cut(hash, ":")
	if !ok || len(salt) != 32 {
		salt = dummy[:32]
	}
	got, e := a.derive(ctx, p, salt)
	if e != nil {
		return false, e
	}
	w, e := hex.DecodeString(want)
	return ok && e == nil && subtle.ConstantTimeCompare(got, w) == 1, nil
}

type bucket struct {
	start time.Time
	count int
}
type loginGate struct {
	mu        sync.Mutex
	entries   map[string]bucket
	nextSweep time.Time
}

func (g *loginGate) admit(address string) bool { return g.admitLimit(address, 15) }
func (g *loginGate) admitLimit(address string, limit int) bool {
	host, _, e := net.SplitHostPort(address)
	if e != nil {
		host = address
	}
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.entries == nil {
		g.entries = map[string]bucket{}
	}
	if !now.Before(g.nextSweep) {
		for k, b := range g.entries {
			if now.Sub(b.start) >= time.Minute {
				delete(g.entries, k)
			}
		}
		g.nextSweep = now.Add(time.Minute)
	}
	b := g.entries[host]
	if now.Sub(b.start) >= time.Minute {
		b = bucket{start: now}
	}
	b.count++
	g.entries[host] = b
	return b.count <= limit
}
