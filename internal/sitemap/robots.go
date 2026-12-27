package sitemap

import (
	"context"
	"io"
	"net/http"
	"net/url"

	"github.com/temoto/robotstxt"
)

// SetTransport replaces the HTTP transport (used for the SSRF guard).
func (d *Discoverer) SetTransport(t http.RoundTripper) { d.httpClient.Transport = t }

// Robots fetches the site's robots.txt once and returns a function saying
// whether a URL may be crawled. A 4xx allows everything and a 5xx blocks
// everything; if the file cannot be fetched at all, crawling is allowed.
func (d *Discoverer) Robots(ctx context.Context, website string) func(string) bool {
	allowAll := func(string) bool { return true }

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, website+"/robots.txt", nil)
	if err != nil {
		return allowAll
	}
	req.Header.Set("User-Agent", d.userAgent)
	resp, err := d.httpClient.Do(req)
	if err != nil {
		return allowAll
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return allowAll
	}
	data, err := robotstxt.FromStatusAndBytes(resp.StatusCode, body)
	if err != nil {
		return allowAll
	}
	group := data.FindGroup(d.userAgent)

	return func(raw string) bool {
		u, err := url.Parse(raw)
		if err != nil {
			return false
		}
		return group.Test(u.RequestURI())
	}
}
