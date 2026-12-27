package api

import (
	"math"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"time"
)

const (
	maxRateLimitClients = 4096
	maxRateLimitBurst   = 10000
)

type tokenBucket struct {
	tokens   float64
	lastSeen time.Time
}

// rateLimiter implements a bounded-memory per-IP token bucket safe for concurrent requests.
type rateLimiter struct {
	mu      sync.Mutex
	rps     float64
	burst   float64
	clients map[string]*tokenBucket
	nowFn   func() time.Time
}

func newRateLimiter(rps float64, burst int) *rateLimiter {
	if math.IsNaN(rps) || math.IsInf(rps, 0) || rps <= 0 {
		return nil
	}
	if burst <= 0 {
		doubled := rps * 2
		if doubled >= maxRateLimitBurst {
			burst = maxRateLimitBurst
		} else {
			burst = int(math.Ceil(doubled))
			if burst < 1 {
				burst = 1
			}
		}
	} else if burst > maxRateLimitBurst {
		burst = maxRateLimitBurst
	}
	return &rateLimiter{
		rps:     rps,
		burst:   float64(burst),
		clients: make(map[string]*tokenBucket),
		nowFn:   time.Now,
	}
}

func (rl *rateLimiter) retryAfterHeader() string {
	if rl == nil || rl.rps <= 0 {
		return "1"
	}
	secs := int(math.Ceil(1 / rl.rps))
	if secs < 1 {
		secs = 1
	}
	return strconv.Itoa(secs)
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		if r.RemoteAddr == "" {
			return "unknown"
		}
		host = r.RemoteAddr
	}
	if addr, pErr := netip.ParseAddr(host); pErr == nil {
		return addr.Unmap().String()
	}
	return host
}

func (rl *rateLimiter) allow(key string) bool {
	if rl == nil {
		return true
	}
	now := rl.nowFn()
	rl.mu.Lock()
	defer rl.mu.Unlock()

	b, ok := rl.clients[key]
	if !ok {
		if len(rl.clients) >= maxRateLimitClients {
			// Evict stale entries first; if still full, evict oldest entry to keep memory bounded.
			cutoff := now.Add(-5 * time.Minute)
			var oldestKey string
			var oldestTime time.Time
			for k, v := range rl.clients {
				if v.lastSeen.Before(cutoff) {
					delete(rl.clients, k)
					continue
				}
				if oldestKey == "" || v.lastSeen.Before(oldestTime) {
					oldestKey = k
					oldestTime = v.lastSeen
				}
			}
			if len(rl.clients) >= maxRateLimitClients && oldestKey != "" {
				delete(rl.clients, oldestKey)
			}
		}
		rl.clients[key] = &tokenBucket{
			tokens:   rl.burst - 1,
			lastSeen: now,
		}
		return true
	}

	elapsed := now.Sub(b.lastSeen).Seconds()
	if elapsed > 0 {
		b.tokens = math.Min(rl.burst, b.tokens+elapsed*rl.rps)
		b.lastSeen = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
