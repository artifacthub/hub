package pkg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/artifacthub/hub/internal/hub"
	"github.com/artifacthub/hub/internal/util"
	"github.com/jackc/pgconn"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/rs/zerolog/log"
	"github.com/satori/uuid"
)

const (
	// Database queries
	updatePackagesViewsDBQ = `select update_packages_views($1::bigint, $2::jsonb)`

	// defaultFlushFrequency represents how often packages views will be
	// written to the database.
	defaultFlushFrequency = 5 * time.Minute

	// defaultFlushTimeout represents the maximum time allowed for a single
	// database flush batch.
	defaultFlushTimeout = 30 * time.Second

	// defaultMaxPendingKeys bounds the in-memory pending map between flushes.
	defaultMaxPendingKeys = 200000

	// defaultMaxFlushRetries bounds retries for clear pre-commit DB errors.
	defaultMaxFlushRetries = 3

	// MaxViewVersionLength is the maximum accepted byte length for a tracked
	// package version.
	MaxViewVersionLength = 256
)

var (
	viewsTrackerPendingKeys = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "package_views_tracker_pending_keys",
		Help: "Current number of pending (package, version, day) keys in the views tracker.",
	})
	viewsTrackerFlushDuration = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name: "package_views_flush_duration_seconds",
		Help: "Duration of packages views database flush operations in seconds.",
	})
	viewsTrackerFlushErrors = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "package_views_flush_errors_total",
		Help: "Total number of packages views database flush errors.",
	}, []string{"retryable"})
	viewsTrackerFlushDropped = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "package_views_flush_dropped_total",
		Help: "Total number of packages views flush batches dropped due to ambiguous errors, exhausted retries, or retry buffer overflow.",
	}, []string{"reason"})
)

func init() {
	prometheus.MustRegister(
		viewsTrackerPendingKeys,
		viewsTrackerFlushDuration,
		viewsTrackerFlushErrors,
		viewsTrackerFlushDropped,
	)
}

// viewKey uniquely identifies a pending view counter bucket.
type viewKey struct {
	packageID string
	version   string
	day       string
}

// ViewsTracker aggregates packages views that are periodically flushed to the
// database. Pending views are held in memory between flushes and are best-effort
// on process crash or ambiguous database write failures. Because package
// existence is checked during the batch DB join rather than per request, an
// attacker bypassing upstream guards with junk UUIDs can fill maxPendingKeys
// until the next flush (an accepted residual risk to keep tracking DB-free).
type ViewsTracker struct {
	db              hub.DB
	flushFrequency  time.Duration
	flushTimeout    time.Duration
	maxPendingKeys  int
	maxFlushRetries int
	now             func() time.Time

	mu         sync.Mutex
	total      map[viewKey]int
	retryCount int
}

// NewViewsTracker creates a new ViewsTracker instance.
func NewViewsTracker(db hub.DB, opts ...func(t *ViewsTracker)) *ViewsTracker {
	t := &ViewsTracker{
		db:              db,
		flushFrequency:  defaultFlushFrequency,
		flushTimeout:    defaultFlushTimeout,
		maxPendingKeys:  defaultMaxPendingKeys,
		maxFlushRetries: defaultMaxFlushRetries,
		now:             time.Now,
		total:           make(map[viewKey]int),
	}
	for _, o := range opts {
		o(t)
	}
	return t
}

// WithFlushFrequency allows configuring the views tracker flush frequency.
func WithFlushFrequency(d time.Duration) func(t *ViewsTracker) {
	return func(t *ViewsTracker) {
		if d > 0 {
			t.flushFrequency = d
		}
	}
}

// WithFlushTimeout allows configuring the database flush timeout.
func WithFlushTimeout(d time.Duration) func(t *ViewsTracker) {
	return func(t *ViewsTracker) {
		if d > 0 {
			t.flushTimeout = d
		}
	}
}

// WithMaxPendingKeys allows configuring the maximum number of pending keys kept
// in memory between flushes.
func WithMaxPendingKeys(n int) func(t *ViewsTracker) {
	return func(t *ViewsTracker) {
		if n > 0 {
			t.maxPendingKeys = n
		}
	}
}

// WithMaxFlushRetries allows configuring the maximum number of consecutive
// retries for clear pre-commit database errors.
func WithMaxFlushRetries(n int) func(t *ViewsTracker) {
	return func(t *ViewsTracker) {
		if n >= 0 {
			t.maxFlushRetries = n
		}
	}
}

// WithNow allows injecting a custom clock function (primarily for testing).
func WithNow(fn func() time.Time) func(t *ViewsTracker) {
	return func(t *ViewsTracker) {
		if fn != nil {
			t.now = fn
		}
	}
}

// ValidateViewInput validates and canonicalizes the package ID and version
// provided to TrackView.
func ValidateViewInput(packageID, version string) (string, error) {
	u, err := uuid.FromString(packageID)
	if err != nil {
		return "", fmt.Errorf("%w: invalid package id", hub.ErrInvalidInput)
	}
	if len(version) == 0 || len(version) > MaxViewVersionLength {
		return "", fmt.Errorf("%w: invalid version", hub.ErrInvalidInput)
	}
	for i := 0; i < len(version); i++ {
		if version[i] < 0x20 || version[i] == 0x7f {
			return "", fmt.Errorf("%w: invalid version", hub.ErrInvalidInput)
		}
	}
	return u.String(), nil
}

// Flusher handles the periodic flushes of packages views. It'll keep running
// until the context provided is done.
func (t *ViewsTracker) Flusher(ctx context.Context, wg *sync.WaitGroup) {
	defer wg.Done()

	doFlush := func(final bool) {
		t.mu.Lock()
		if len(t.total) == 0 {
			t.mu.Unlock()
			return
		}
		t.mu.Unlock()
		if err := t.flushBatch(final); err != nil {
			log.Error().Err(err).Msg("error flushing packages views")
		}
	}
	ticker := time.NewTicker(t.flushFrequency)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			doFlush(false)
		case <-ctx.Done():
			doFlush(true)
			return
		}
	}
}

// TrackView tracks a single view for a given package version.
func (t *ViewsTracker) TrackView(packageID, version string) error {
	// Validate and canonicalize input
	canonicalID, err := ValidateViewInput(packageID, version)
	if err != nil {
		return err
	}

	// Track view using UTC day
	key := viewKey{
		packageID: canonicalID,
		version:   version,
		day:       t.now().UTC().Format("2006-01-02"),
	}
	t.mu.Lock()
	if _, exists := t.total[key]; !exists && len(t.total) >= t.maxPendingKeys {
		t.mu.Unlock()
		return hub.ErrViewsTrackerOverflow
	}
	t.total[key]++
	viewsTrackerPendingKeys.Set(float64(len(t.total)))
	t.mu.Unlock()

	return nil
}

// flush writes the aggregated packages views to the database (non-final).
func (t *ViewsTracker) flush() error {
	return t.flushBatch(false)
}

// flushBatch writes the aggregated packages views to the database. When final
// is true (shutdown), retryable errors are logged and counted as dropped rather
// than requeued into an exiting process.
func (t *ViewsTracker) flushBatch(final bool) error {
	// Swap pending map under a short lock
	t.mu.Lock()
	if len(t.total) == 0 {
		t.mu.Unlock()
		return nil
	}
	batch := t.total
	t.total = make(map[viewKey]int)
	viewsTrackerPendingKeys.Set(0)
	t.mu.Unlock()

	// Prepare data for database update outside the mutex
	keys := make([]viewKey, 0, len(batch))
	totalViews := 0
	for k, count := range batch {
		keys = append(keys, k)
		totalViews += count
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].packageID != keys[j].packageID {
			return keys[i].packageID < keys[j].packageID
		}
		if keys[i].version != keys[j].version {
			return keys[i].version < keys[j].version
		}
		return keys[i].day < keys[j].day
	})
	data := make([][]interface{}, 0, len(keys))
	for _, key := range keys {
		data = append(data, []interface{}{key.packageID, key.version, key.day, batch[key]})
	}
	dataJSON, err := json.Marshal(data)
	if err != nil {
		viewsTrackerFlushDropped.WithLabelValues("marshal_error").Inc()
		return err
	}

	// Write data to database with a bounded timeout
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), t.flushTimeout)
	defer cancel()
	_, err = t.db.Exec(
		ctx,
		updatePackagesViewsDBQ,
		util.DBLockKeyUpdatePackagesViews,
		dataJSON,
	)
	viewsTrackerFlushDuration.Observe(time.Since(start).Seconds())
	if err == nil {
		t.mu.Lock()
		t.retryCount = 0
		t.mu.Unlock()
		return nil
	}

	// On final shutdown flush, never requeue into an exiting process; count and
	// log the dropped batch explicitly (Prometheus may not scrape before exit).
	if final {
		t.mu.Lock()
		t.retryCount = 0
		t.mu.Unlock()
		viewsTrackerFlushErrors.WithLabelValues("false").Inc()
		viewsTrackerFlushDropped.WithLabelValues("shutdown_error").Inc()
		log.Error().
			Err(err).
			Int("dropped_keys", len(batch)).
			Int("dropped_views", totalViews).
			Msg("dropping pending packages views on shutdown after flush error")
		return err
	}

	// Only requeue clear pre-commit/connection failures to avoid double-counting
	// ambiguous writes that may have already committed.
	if isRetryablePreCommitError(err) {
		t.mu.Lock()
		if t.retryCount < t.maxFlushRetries {
			t.retryCount++
			overflowed := false
			for k, count := range batch {
				if _, exists := t.total[k]; !exists && len(t.total) >= t.maxPendingKeys {
					overflowed = true
					continue
				}
				t.total[k] += count
			}
			viewsTrackerPendingKeys.Set(float64(len(t.total)))
			t.mu.Unlock()
			viewsTrackerFlushErrors.WithLabelValues("true").Inc()
			if overflowed {
				viewsTrackerFlushDropped.WithLabelValues("retry_overflow").Inc()
			}
			return err
		}
		t.retryCount = 0
		t.mu.Unlock()
		viewsTrackerFlushErrors.WithLabelValues("false").Inc()
		viewsTrackerFlushDropped.WithLabelValues("retries_exhausted").Inc()
		return err
	}

	t.mu.Lock()
	t.retryCount = 0
	t.mu.Unlock()
	viewsTrackerFlushErrors.WithLabelValues("false").Inc()
	viewsTrackerFlushDropped.WithLabelValues("ambiguous_error").Inc()
	return err
}

// isRetryablePreCommitError returns true only when err clearly indicates that
// the write did not commit (connection establishment or explicit PostgreSQL
// pre-commit/serialization/deadlock error).
func isRetryablePreCommitError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return false
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return true
	}
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, syscall.ENETUNREACH) {
		return true
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		if strings.HasPrefix(pgErr.Code, "08") {
			return true
		}
		switch pgErr.Code {
		case "40001", "40P01", "53300", "55P03", "57P03":
			return true
		}
	}
	return false
}
