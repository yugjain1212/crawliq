package crawler

import (
	"net/url"
	"sync"
	"time"
)

// hostLimiter spaces out requests to the same host.
type hostLimiter struct {
	mu    sync.Mutex
	delay time.Duration
	next  map[string]time.Time
}

func (l *hostLimiter) wait(rawURL string) {
	if l.delay <= 0 {
		return
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return
	}
	l.mu.Lock()
	at := l.next[u.Host]
	if now := time.Now(); at.Before(now) {
		at = now
	}
	l.next[u.Host] = at.Add(l.delay)
	l.mu.Unlock()
	time.Sleep(time.Until(at))
}
