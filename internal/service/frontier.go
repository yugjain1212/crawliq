package service

import (
	"net/url"
	"strings"
)

// frontier decides which URLs are worth fetching: same site, allowed by
// robots.txt, not seen before, and within the page limit.
type frontier struct {
	host    string
	allowed func(string) bool
	seen    map[string]bool
	max     int // 0 means no limit
}

func newFrontier(website string, max int, allowed func(string) bool) *frontier {
	u, _ := url.Parse(website)
	return &frontier{host: bareHost(u), allowed: allowed, seen: map[string]bool{}, max: max}
}

func bareHost(u *url.URL) string {
	return strings.TrimPrefix(strings.ToLower(u.Host), "www.")
}

// add returns the URLs that are new and crawlable, and marks them as seen.
func (f *frontier) add(urls []string) []string {
	var out []string
	for _, raw := range urls {
		if f.max > 0 && len(f.seen) >= f.max {
			break
		}
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || bareHost(u) != f.host {
			continue
		}
		u.Fragment = ""
		u.Host = strings.ToLower(u.Host)
		if u.Path == "" {
			u.Path = "/"
		}
		s := u.String()
		if f.seen[s] || !f.allowed(s) {
			continue
		}
		f.seen[s] = true
		out = append(out, s)
	}
	return out
}
