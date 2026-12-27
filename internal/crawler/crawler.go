package crawler

import (
	"bytes"
	"context"
	"io"
	"net/url"
	"time"

	"github.com/rs/zerolog/log"
	"golang.org/x/net/html/charset"
	"github.com/yugjain1212/crawliq/internal/workers"
)

type Crawler struct {
	fetcher *Fetcher
	limiter hostLimiter
}

func NewCrawler(fetcher *Fetcher) *Crawler {
	return &Crawler{
		fetcher: fetcher,
		limiter: hostLimiter{next: map[string]time.Time{}},
	}
}

// SetPerHostDelay sets the pause between requests to the same host.
func (cr *Crawler) SetPerHostDelay(d time.Duration) { cr.limiter.delay = d }
func (cr *Crawler) ProcessJob(job workers.Job, timeout time.Duration) workers.Result {
	cr.limiter.wait(job.URL) // before the timeout starts

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	fetchResult, err := cr.fetcher.Fetch(ctx, job.URL)
	if err != nil {
		errMsg := err.Error()
		log.Debug().Str("url", job.URL).Err(err).Msg("fetch failed")
		return workers.Result{
			Job:   job,
			Error: &errMsg,
		}
	}
	result := workers.Result{
		Job:            job,
		StatusCode:     intPtr(fetchResult.StatusCode),
		ContentType:    strPtr(fetchResult.ContentType),
		ContentLength:  int64Ptr(fetchResult.ContentLength),
		ResponseTimeMs: intPtr(int(fetchResult.ResponseTime.Milliseconds())),
	}

	if IsHTML(fetchResult.ContentType) {
		// Postgres only accepts UTF-8 without NUL bytes, and one bad
		// page would otherwise make the whole batch insert fail.
		body := toUTF8(fetchResult.Body, fetchResult.ContentType)
		parsed, err := ParseHTML(body)
		if err != nil {
			log.Debug().Str("url", job.URL).Err(err).Msg("html parse failed")
		} else {
			result.Title = strPtr(parsed.Title)
			// Relative links resolve against the URL after redirects.
			if fetchResult.StatusCode < 300 {
				result.Links = resolveLinks(fetchResult.FinalURL, parsed.Links)
			}
		}
		result.HTML = strPtr(string(body))
	}

	return result
}

func intPtr(v int) *int       { return &v }
func strPtr(v string) *string { return &v }
func int64Ptr(v int64) *int64 { return &v }

func toUTF8(body []byte, contentType string) []byte {
	if r, err := charset.NewReader(bytes.NewReader(body), contentType); err == nil {
		if converted, err := io.ReadAll(r); err == nil {
			body = converted
		}
	}
	body = bytes.ToValidUTF8(body, []byte("\uFFFD"))
	return bytes.ReplaceAll(body, []byte{0}, nil)
}

func resolveLinks(pageURL string, hrefs []string) []string {
	base, err := url.Parse(pageURL)
	if err != nil {
		return nil
	}
	links := make([]string, 0, len(hrefs))
	for _, h := range hrefs {
		if ref, err := url.Parse(h); err == nil {
			links = append(links, base.ResolveReference(ref).String())
		}
	}
	return links
}
