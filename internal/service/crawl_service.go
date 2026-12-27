// Package service contains the orchestration layer that wires together
// the repositories, sitemap discovery, and worker pool into a single
// "crawl this URL" operation. Handlers stay thin and translate HTTP ↔
// service; storage stays thin and translates SQL ↔ models; everything
// in between lives here.
package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/yugjain1212/crawliq/config"
	"github.com/yugjain1212/crawliq/internal/models"
	"github.com/yugjain1212/crawliq/internal/audit"
	"github.com/yugjain1212/crawliq/internal/sitemap"
	"github.com/yugjain1212/crawliq/internal/storage"
	"github.com/yugjain1212/crawliq/internal/workers"
)

// Sentinel errors the handler layer can branch on without inspecting
// underlying pgx/network errors directly.
var (
	ErrInvalidURL      = errors.New("invalid website URL")
	ErrCrawlNotFound   = errors.New("crawl not found")
	ErrPageNotFound    = errors.New("page not found")
	ErrCrawlRunning    = errors.New("crawl is already running")
)

// CrawlService is the public face of the orchestration layer.
type CrawlService struct {
	crawlRepo  *storage.CrawlRepository
	pageRepo   *storage.PageRepository
	discoverer *sitemap.Discoverer
	dispatcher *workers.Dispatcher
	cfg        config.CrawlerConfig

	// inflight guards against two simultaneous POST /crawls for the
	// same website hammering the same upstream at once. It maps a
	// normalized website URL to the crawl id currently running.
	inflight   map[string]int64
	inflightMu sync.Mutex

	// ctx is cancelled on shutdown; wg tracks running crawls.
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// Shutdown stops running crawls and waits for them, up to ctx's deadline.
func (s *CrawlService) Shutdown(ctx context.Context) {
	s.cancel()
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// NewCrawlService assembles the service from its dependencies. Each
// piece is constructed in main.go and injected here so this package
// has no package-level state and stays trivially testable.
func NewCrawlService(
	crawlRepo *storage.CrawlRepository,
	pageRepo *storage.PageRepository,
	discoverer *sitemap.Discoverer,
	dispatcher *workers.Dispatcher,
	cfg config.CrawlerConfig,
) *CrawlService {
	ctx, cancel := context.WithCancel(context.Background())
	return &CrawlService{
		ctx:        ctx,
		cancel:     cancel,
		crawlRepo:  crawlRepo,
		pageRepo:   pageRepo,
		discoverer: discoverer,
		dispatcher: dispatcher,
		cfg:        cfg,
		inflight:   make(map[string]int64),
	}
}

// StartCrawlInput is the minimal payload needed to kick off a new
// crawl. The handler is responsible for validating the raw string
// before handing it to the service.
type StartCrawlInput struct {
	Website string
}

// StartCrawl validates the input, normalizes the URL, deduplicates
// against any currently in-flight crawl for the same website, persists
// a pending crawl row, then runs the actual crawl in a goroutine and
// returns immediately with the created crawl. The caller polls
// GET /crawls/:id to see when it finishes.
func (s *CrawlService) StartCrawl(ctx context.Context, in StartCrawlInput) (*models.Crawl, error) {
	normalized, err := normalizeWebsite(in.Website)
	if err != nil {
		return nil, err
	}

	s.inflightMu.Lock()
	if existing, ok := s.inflight[normalized]; ok {
		s.inflightMu.Unlock()
		// Return the existing crawl rather than starting a duplicate —
		// the client can poll it for progress.
		existingCrawl, err := s.crawlRepo.GetByID(ctx, existing)
		if err != nil {
			return nil, fmt.Errorf("looking up in-flight crawl: %w", err)
		}
		return existingCrawl, ErrCrawlRunning
	}

	crawl, err := s.crawlRepo.Create(ctx, normalized)
	if err != nil {
		s.inflightMu.Unlock()
		return nil, fmt.Errorf("creating crawl row: %w", err)
	}

	s.inflight[normalized] = crawl.ID
	s.inflightMu.Unlock()

	// Run the crawl in the background. We intentionally use a fresh
	// context (decoupled from the HTTP request) so the caller can
	// disconnect and the crawl still completes. The lifetime of the
	// crawl is bounded by s.cfg.RequestTimeout per page.
	s.wg.Add(1)
	go s.runCrawl(crawl.ID, normalized)

	return crawl, nil
}

// GetCrawl is a thin pass-through to the repository, translating the
// storage sentinel into the service-level one for the handler layer.
func (s *CrawlService) GetCrawl(ctx context.Context, id int64) (*models.Crawl, error) {
	c, err := s.crawlRepo.GetByID(ctx, id)
	if err != nil {
		if errors.Is(err, storage.ErrCrawlNotFound) {
			return nil, ErrCrawlNotFound
		}
		return nil, err
	}
	return c, nil
}

// DeleteCrawl removes a crawl row (and its pages via FK cascade).
// Returns ErrCrawlNotFound if the id doesn't exist.
func (s *CrawlService) DeleteCrawl(ctx context.Context, id int64) error {
	if err := s.crawlRepo.Delete(ctx, id); err != nil {
		if errors.Is(err, storage.ErrCrawlNotFound) {
			return ErrCrawlNotFound
		}
		return err
	}
	return nil
}

// GetCrawlPages returns a paginated slice of pages belonging to a
// crawl, plus the total page count for the client's pagination UI.
func (s *CrawlService) GetCrawlPages(ctx context.Context, crawlID int64, opts storage.PageListOptions) ([]*models.Page, int64, error) {
	// Make sure the crawl exists before listing — better error than
	// "0 results, total 0" for a typo'd crawl id.
	if _, err := s.crawlRepo.GetByID(ctx, crawlID); err != nil {
		if errors.Is(err, storage.ErrCrawlNotFound) {
			return nil, 0, ErrCrawlNotFound
		}
		return nil, 0, err
	}
	pages, total, err := s.pageRepo.GetByCrawlID(ctx, crawlID, opts)
	if err != nil {
		return nil, 0, err
	}
	return pages, total, nil
}

// GetCrawlIssues runs the SEO audit over a crawl's stored pages.
func (s *CrawlService) GetCrawlIssues(ctx context.Context, crawlID int64) ([]audit.Issue, error) {
	if _, err := s.GetCrawl(ctx, crawlID); err != nil {
		return nil, err
	}
	a := audit.New()
	if err := s.pageRepo.EachForAudit(ctx, crawlID, a.Add); err != nil {
		return nil, err
	}
	return a.Issues(), nil
}

// GetPage looks up a single page by id.
func (s *CrawlService) GetPage(ctx context.Context, id int64) (*models.Page, error) {
	p, err := s.pageRepo.GetByID(ctx, id)
	if err != nil {
		if errors.Is(err, storage.ErrPageNotFound) {
			return nil, ErrPageNotFound
		}
		return nil, err
	}
	return p, nil
}

// batchSize bounds how much page HTML is held in memory, and is how often the
// crawl's counters are updated.
const batchSize = 50

// runCrawl is the background pipeline. It starts from the home page and the
// sitemap, then follows links level by level up to MaxDepth.
func (s *CrawlService) runCrawl(crawlID int64, website string) {
	defer s.wg.Done()
	defer func() {
		s.inflightMu.Lock()
		delete(s.inflight, website)
		s.inflightMu.Unlock()
	}()

	log.Info().Int64("crawl_id", crawlID).Str("website", website).Msg("starting crawl")

	if err := s.crawlRepo.UpdateStatus(s.ctx, crawlID, models.CrawlStatusRunning); err != nil {
		log.Error().Err(err).Int64("crawl_id", crawlID).Msg("failed to mark crawl as running")
		s.markFailed(crawlID, "could not transition to running")
		return
	}

	discoveryCtx, cancel := context.WithTimeout(s.ctx, 60*time.Second)
	defer cancel()

	allowed := func(string) bool { return true }
	if s.cfg.RespectRobotsTxt {
		allowed = s.discoverer.Robots(discoveryCtx, website)
	}

	var seeds []string
	discovery, err := s.discoverer.Discover(discoveryCtx, website)
	if err != nil {
		log.Warn().Err(err).Int64("crawl_id", crawlID).Msg("sitemap discovery failed")
	} else {
		seeds = discovery.URLs
	}

	f := newFrontier(website, s.cfg.MaxPagesPerCrawl, allowed)
	level := f.add(append([]string{website}, seeds...))
	total, success, failed := 0, 0, 0
	var insertErr error

	for depth := 0; len(level) > 0 && insertErr == nil; depth++ {
		var next []string
		for start := 0; start < len(level) && insertErr == nil && s.ctx.Err() == nil; start += batchSize {
			end := min(start+batchSize, len(level))
			results := s.dispatcher.Dispatch(s.ctx, crawlID, level[start:end])

			pages := make([]*models.Page, 0, len(results))
			for _, r := range results {
				if r.Succeeded() && *r.StatusCode >= 200 && *r.StatusCode < 300 {
					success++
				} else {
					failed++
				}
				if depth < s.cfg.MaxDepth {
					next = append(next, f.add(r.Links)...)
				}
				pages = append(pages, &models.Page{
					CrawlID:        r.Job.CrawlID,
					URL:            r.Job.URL,
					StatusCode:     r.StatusCode,
					ContentType:    r.ContentType,
					ContentLength:  r.ContentLength,
					ResponseTimeMs: r.ResponseTimeMs,
					Title:          r.Title,
					HTML:           r.HTML,
					Error:          r.Error,
				})
			}
			total += len(results)
			insertErr = s.savePages(crawlID, pages, total, success, failed)
		}
		if s.ctx.Err() != nil {
			break
		}
		level = next
	}

	status := models.CrawlStatusCompleted
	if insertErr != nil || s.ctx.Err() != nil || success == 0 {
		status = models.CrawlStatusFailed
	}

	ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	if err := s.crawlRepo.Complete(ctx, crawlID, storage.CompleteStats{
		Status:      status,
		TotalPages:  total,
		Success:     success,
		FailedPages: failed,
	}); err != nil {
		log.Error().Err(err).Int64("crawl_id", crawlID).Msg("finalizing crawl failed")
		return
	}

	log.Info().Int64("crawl_id", crawlID).Int("total", total).Int("success", success).
		Int("failed", failed).Str("status", string(status)).AnErr("insert_error", insertErr).
		Msg("crawl finished")
}

// savePages stores one batch and publishes the running totals.
func (s *CrawlService) savePages(crawlID int64, pages []*models.Page, total, success, failed int) error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	if _, err := s.pageRepo.BulkInsert(ctx, pages); err != nil {
		log.Error().Err(err).Int64("crawl_id", crawlID).Msg("bulk insert of pages failed")
		return err
	}
	if err := s.crawlRepo.UpdateProgress(ctx, crawlID, total, success, failed); err != nil {
		log.Warn().Err(err).Msg("progress update failed")
	}
	return nil
}

// markFailed is a tiny helper for the early-exit paths where the
// crawl never even produced results (discovery failure, etc.). It
// mirrors the Complete path but doesn't try to write any page stats.
func (s *CrawlService) markFailed(crawlID int64, reason string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := s.crawlRepo.Complete(ctx, crawlID, storage.CompleteStats{
		Status: models.CrawlStatusFailed,
	}); err != nil {
		log.Error().Err(err).Int64("crawl_id", crawlID).Msg("could not mark crawl as failed")
		return
	}
	log.Warn().Int64("crawl_id", crawlID).Str("reason", reason).Msg("crawl marked failed")
}

// normalizeWebsite trims whitespace, requires a scheme, and returns the
// canonical "<scheme>://<host>" form (no trailing slash, no path) so
// two clients asking to crawl "https://Example.com/" and
// "example.com" don't get duplicate inflight entries.
func normalizeWebsite(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%w: empty URL", ErrInvalidURL)
	}

	if !strings.Contains(trimmed, "://") {
		trimmed = "https://" + trimmed
	}

	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidURL, err)
	}
	if u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("%w: missing scheme or host", ErrInvalidURL)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("%w: only http and https are supported", ErrInvalidURL)
	}

	u.Host = strings.ToLower(u.Host)
	u.Path = ""
	u.RawPath = ""
	u.Fragment = ""
	u.User = nil
	u.RawQuery = ""
	return u.String(), nil
}