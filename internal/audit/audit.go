// Package audit holds the technical SEO checks (Phase 2). It is pure: pages
// go in, issues come out, so it is easy to test without a database.
package audit

import (
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

type Severity string

const (
	High   Severity = "high"
	Medium Severity = "medium"
	Low    Severity = "low"
)

type Issue struct {
	Code     string   `json:"code"`
	Severity Severity `json:"severity"`
	URL      string   `json:"url"`
	Detail   string   `json:"detail,omitempty"`
}

// Auditor is fed one page at a time, so a large crawl's HTML never has to be
// held in memory all at once.
type Auditor struct {
	issues []Issue
	titles map[string][]string // title -> URLs
	status map[string]int      // URL -> status code
	links  map[string][]string // page -> links on it
}

func New() *Auditor {
	return &Auditor{
		issues: []Issue{},
		titles: map[string][]string{},
		status: map[string]int{},
		links:  map[string][]string{},
	}
}

func (a *Auditor) report(code string, s Severity, pageURL, detail string) {
	a.issues = append(a.issues, Issue{code, s, pageURL, detail})
}

// Add checks one page. status is 0 when the fetch failed.
func (a *Auditor) Add(pageURL string, status int, html string) {
	a.status[pageURL] = status
	switch {
	case status == 0:
		a.report("fetch_failed", High, pageURL, "")
		return
	case status >= 400:
		a.report("http_error", High, pageURL, strconv.Itoa(status))
		return
	case html == "":
		return
	}

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return
	}

	title := strings.TrimSpace(doc.Find("head title").First().Text())
	if title == "" {
		a.report("missing_title", High, pageURL, "")
	} else {
		a.titles[title] = append(a.titles[title], pageURL)
		if n := len([]rune(title)); n > 60 {
			a.report("long_title", Low, pageURL, strconv.Itoa(n)+" characters")
		}
	}
	if strings.TrimSpace(doc.Find(`meta[name="description" i]`).AttrOr("content", "")) == "" {
		a.report("missing_meta_description", Medium, pageURL, "")
	}
	if n := doc.Find("h1").Length(); n == 0 {
		a.report("missing_h1", Medium, pageURL, "")
	} else if n > 1 {
		a.report("multiple_h1", Low, pageURL, strconv.Itoa(n)+" h1 tags")
	}
	if doc.Find(`link[rel="canonical" i]`).Length() == 0 {
		a.report("missing_canonical", Low, pageURL, "")
	}
	if strings.Contains(strings.ToLower(doc.Find(`meta[name="robots" i]`).AttrOr("content", "")), "noindex") {
		a.report("noindex", Medium, pageURL, "")
	}
	if n := doc.Find("img:not([alt])").Length(); n > 0 {
		a.report("images_missing_alt", Medium, pageURL, strconv.Itoa(n)+" images")
	}

	base, err := url.Parse(pageURL)
	if err != nil {
		return
	}
	doc.Find("a[href]").Each(func(_ int, s *goquery.Selection) {
		ref, err := url.Parse(strings.TrimSpace(s.AttrOr("href", "")))
		if err != nil {
			return
		}
		target := base.ResolveReference(ref)
		target.Fragment = ""
		a.links[pageURL] = append(a.links[pageURL], target.String())
	})
}

// Issues adds the checks that need the whole crawl, then returns everything
// sorted by severity.
func (a *Auditor) Issues() []Issue {
	out := append([]Issue{}, a.issues...)
	for title, urls := range a.titles {
		if len(urls) < 2 {
			continue
		}
		for _, u := range urls {
			out = append(out, Issue{"duplicate_title", Medium, u, title})
		}
	}
	for page, links := range a.links {
		done := map[string]bool{}
		for _, l := range links {
			code, crawled := a.status[l]
			if crawled && (code == 0 || code >= 400) && !done[l] {
				done[l] = true
				out = append(out, Issue{"broken_link", High, page, l})
			}
		}
	}
	rank := map[Severity]int{High: 0, Medium: 1, Low: 2}
	sort.Slice(out, func(i, j int) bool {
		x, y := out[i], out[j]
		if x.Severity != y.Severity {
			return rank[x.Severity] < rank[y.Severity]
		}
		if x.Code != y.Code {
			return x.Code < y.Code
		}
		return x.URL+x.Detail < y.URL+y.Detail
	})
	return out
}
