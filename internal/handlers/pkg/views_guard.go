package pkg

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/satori/uuid"
)

// Low-cardinality Prometheus action and reason labels for package_views_requests_total.
const (
	viewsActionAccepted   = "accepted"
	viewsActionSuppressed = "suppressed"

	viewsReasonOK              = "ok"
	viewsReasonAPIKey          = "api_key"
	viewsReasonInvalidInput    = "invalid_input"
	viewsReasonBotUA           = "bot_ua"
	viewsReasonCrossSite       = "cross_site"
	viewsReasonDuplicate       = "duplicate"
	viewsReasonVersionSweep    = "version_sweep"
	viewsReasonClientCap       = "client_cap"
	viewsReasonGuardOverflow   = "guard_overflow"
	viewsReasonTrackerOverflow = "tracker_overflow"
	viewsReasonUnknownClient   = "unknown_client"
)

const (
	defaultDedupWindow           = 20 * time.Minute
	defaultVersionSweepWindow    = 24 * time.Hour
	defaultMaxVersionsPerPackage = 12
	defaultGlobalWindow          = 24 * time.Hour
	defaultMaxViewsPerClient     = 300
	defaultMaxTrackedClients     = 100000
	defaultMaxTrackedEntries     = 2000000
	defaultUnknownClientMaxViews = 100

	viewsGuardNumShards = 64
	viewsGuardSweepStep = 64
)

// botTokenRE matches standalone "bot" tokens or "bot" immediately followed by
// common crawler delimiters ('/', ';', '-'), catching Googlebot/2.1,
// Googlebot-Image, AdsBot-Google, PetalBot;, GPTBot/1.0, etc. without matching
// device models such as "CUBOT X50".
var botTokenRE = regexp.MustCompile(`(?i)(?:\bbot\b|bot[/;-])`)

// defaultBotUserAgents is a compact, case-insensitive denylist of unmistakable
// crawlers, headless automation tools, HTTP libraries, and named AI scrapers.
var defaultBotUserAgents = []string{
	"crawler",
	"spider",
	"headlesschrome",
	"playwright",
	"puppeteer",
	"phantomjs",
	"curl/",
	"python-requests",
	"go-http-client",
	"googlebot",
	"bingbot",
	"gptbot",
	"claudebot",
	"bytespider",
	"ccbot",
	"perplexitybot",
	"amazonbot",
	"petalbot",
	"adsbot",
	"yandexbot",
	"baiduspider",
	"duckduckbot",
	"applebot",
	"ahrefsbot",
	"semrushbot",
}

var (
	packageViewsRequestsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "package_views_requests_total",
		Help: "Total number of package view tracking requests partitioned by action and reason.",
	}, []string{"action", "reason"})

	packageViewsHeaderObservationsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "package_views_header_observations_total",
		Help: "Low-cardinality header observations for package view tracking requests.",
	}, []string{"header", "value"})

	packageViewsClientClassificationTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "package_views_client_classification_total",
		Help: "Client IP classification counts for package view tracking requests.",
	}, []string{"kind"})

	packageViewsGuardActiveClients = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "package_views_guard_active_clients",
		Help: "Current number of active client buckets tracked by ViewsGuard.",
	})

	packageViewsGuardActiveEntries = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "package_views_guard_active_entries",
		Help: "Current number of active (package, version) entries tracked across all clients in ViewsGuard.",
	})
)

func init() {
	prometheus.MustRegister(
		packageViewsRequestsTotal,
		packageViewsHeaderObservationsTotal,
		packageViewsClientClassificationTotal,
		packageViewsGuardActiveClients,
		packageViewsGuardActiveEntries,
	)
}

// viewsGuardLimits defines built-in parameters for package view admission
// checks and per-client rate/sweep protection.
type viewsGuardLimits struct {
	dedupWindow           time.Duration
	versionSweepWindow    time.Duration
	maxVersionsPerPackage int
	globalWindow          time.Duration
	maxViewsPerClient     int
	maxTrackedClients     int
	maxTrackedEntries     int
	unknownClientMaxViews int
}

// defaultViewsGuardLimits returns the built-in views tracking limits.
func defaultViewsGuardLimits() viewsGuardLimits {
	return viewsGuardLimits{
		dedupWindow:           defaultDedupWindow,
		versionSweepWindow:    defaultVersionSweepWindow,
		maxVersionsPerPackage: defaultMaxVersionsPerPackage,
		globalWindow:          defaultGlobalWindow,
		maxViewsPerClient:     defaultMaxViewsPerClient,
		maxTrackedClients:     defaultMaxTrackedClients,
		maxTrackedEntries:     defaultMaxTrackedEntries,
		unknownClientMaxViews: defaultUnknownClientMaxViews,
	}
}

// validate checks that all duration and bound values are valid.
func (l viewsGuardLimits) validate() error {
	if l.dedupWindow <= 0 {
		return fmt.Errorf("invalid dedupWindow: must be > 0")
	}
	if l.versionSweepWindow <= 0 {
		return fmt.Errorf("invalid versionSweepWindow: must be > 0")
	}
	if l.maxVersionsPerPackage <= 0 {
		return fmt.Errorf("invalid maxVersionsPerPackage: must be > 0")
	}
	if l.globalWindow <= 0 {
		return fmt.Errorf("invalid globalWindow: must be > 0")
	}
	if l.dedupWindow > l.globalWindow {
		return fmt.Errorf("invalid dedupWindow: must be <= globalWindow")
	}
	if l.versionSweepWindow > l.globalWindow {
		return fmt.Errorf("invalid versionSweepWindow: must be <= globalWindow")
	}
	if l.maxViewsPerClient <= 0 {
		return fmt.Errorf("invalid maxViewsPerClient: must be > 0")
	}
	if l.maxTrackedClients <= 0 {
		return fmt.Errorf("invalid maxTrackedClients: must be > 0")
	}
	if l.maxTrackedEntries <= 0 {
		return fmt.Errorf("invalid maxTrackedEntries: must be > 0")
	}
	if l.unknownClientMaxViews <= 0 {
		return fmt.Errorf("invalid unknownClientMaxViews: must be > 0")
	}
	return nil
}

// clientKey is a keyed hash of a normalized client IP prefix (IPv4 /32 or IPv6 /64).
type clientKey [16]byte

// clientPkgVer is a fixed-size keyed hash identifying a (packageID, version)
// pair without retaining variable-length strings on the heap.
type clientPkgVer struct {
	pkgHash uint64
	verHash uint64
}

// clientViewEntry tracks compact expiry timestamps (seconds since guard epoch)
// for a single (packageID, version) counted for a client.
type clientViewEntry struct {
	dedupUntil  uint32
	sweepUntil  uint32
	globalUntil uint32
}

type clientState struct {
	entries   map[clientPkgVer]clientViewEntry
	expiresAt uint32
}

type viewsGuardShard struct {
	mu         sync.Mutex
	clients    map[clientKey]*clientState
	entries    int
	maxClients int
	maxEntries int
	ops        uint64
}

// viewsGuard performs request admission checks (bot UA, Sec-Fetch-Site) and
// bounded per-client deduplication, version-sweep, and velocity caps. When a
// shard reaches maxClients or maxEntries after expiring stale clients and
// selectively evicting single-entry post-dedup visitors, excess new entries
// fail closed with guard_overflow to preserve active bot budgets and bound heap.
type viewsGuard struct {
	limits        viewsGuardLimits
	hmacKey       [32]byte
	now           func() time.Time
	epochSec      int64
	dedupSecs     uint32
	sweepSecs     uint32
	globalSecs    uint32
	reportMetrics bool

	shards [viewsGuardNumShards]viewsGuardShard

	unknownMu         sync.Mutex
	unknownTimestamps []int64
}

// viewsGuardOption configures optional viewsGuard behavior.
type viewsGuardOption func(*viewsGuard)

// withGuardNow injects a custom clock function (primarily for testing).
func withGuardNow(fn func() time.Time) viewsGuardOption {
	return func(g *viewsGuard) {
		if fn != nil {
			g.now = fn
		}
	}
}

// withoutGuardMetrics disables Prometheus gauge updates (primarily for testing).
func withoutGuardMetrics() viewsGuardOption {
	return func(g *viewsGuard) {
		g.reportMetrics = false
	}
}

// newViewsGuard creates a new viewsGuard instance from validated limits.
func newViewsGuard(limits viewsGuardLimits, opts ...viewsGuardOption) *viewsGuard {
	if err := limits.validate(); err != nil {
		panic(err)
	}

	g := &viewsGuard{
		limits:        limits,
		now:           time.Now,
		dedupSecs:     durationToSecsCeil(limits.dedupWindow),
		sweepSecs:     durationToSecsCeil(limits.versionSweepWindow),
		globalSecs:    durationToSecsCeil(limits.globalWindow),
		reportMetrics: true,
	}
	// crypto/rand.Read never returns an error since Go 1.24.
	_, _ = rand.Read(g.hmacKey[:])
	for _, opt := range opts {
		opt(g)
	}
	// Anchor relative uint32 timestamps 1 day before initial clock value so
	// timestamps remain strictly > 0 for ~136 years of monotonic progression.
	g.epochSec = g.now().Unix() - 86400

	// Distribute maxTrackedClients and maxTrackedEntries across shards.
	baseClients := limits.maxTrackedClients / viewsGuardNumShards
	remClients := limits.maxTrackedClients % viewsGuardNumShards
	baseEntries := limits.maxTrackedEntries / viewsGuardNumShards
	remEntries := limits.maxTrackedEntries % viewsGuardNumShards
	for i := range g.shards {
		shardClients := baseClients
		if i < remClients {
			shardClients++
		}
		if shardClients < 1 {
			shardClients = 1
		}
		shardEntries := baseEntries
		if i < remEntries {
			shardEntries++
		}
		if shardEntries < 1 {
			shardEntries = 1
		}
		g.shards[i] = viewsGuardShard{
			clients:    make(map[clientKey]*clientState),
			maxClients: shardClients,
			maxEntries: shardEntries,
		}
	}

	return g
}

func durationToSecsCeil(d time.Duration) uint32 {
	secs := (d + time.Second - 1) / time.Second
	if secs < 1 {
		return 1
	}
	if secs > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(secs)
}

func (g *viewsGuard) nowRelSec() uint32 {
	diff := g.now().Unix() - g.epochSec
	if diff < 1 {
		return 1
	}
	if diff > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(diff)
}

// checkHeaders inspects Fetch Metadata (Sec-Fetch-Site) and User-Agent headers,
// recording low-cardinality observations and returning whether the request is
// admitted by Layer 1 heuristics.
func (g *viewsGuard) checkHeaders(r *http.Request) (allow bool, reason string) {
	// Sec-Fetch-Site observation and cross-site check
	sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	switch sfs {
	case "":
		packageViewsHeaderObservationsTotal.WithLabelValues("sec_fetch_site", "missing").Inc()
	case "same-origin":
		packageViewsHeaderObservationsTotal.WithLabelValues("sec_fetch_site", "same_origin").Inc()
	case "same-site":
		packageViewsHeaderObservationsTotal.WithLabelValues("sec_fetch_site", "same_site").Inc()
	case "cross-site":
		packageViewsHeaderObservationsTotal.WithLabelValues("sec_fetch_site", "cross_site").Inc()
	case "none":
		packageViewsHeaderObservationsTotal.WithLabelValues("sec_fetch_site", "none").Inc()
	default:
		packageViewsHeaderObservationsTotal.WithLabelValues("sec_fetch_site", "other").Inc()
	}

	// User-Agent observation and bot denylist check
	ua := strings.TrimSpace(r.UserAgent())
	uaLower := strings.ToLower(ua)
	isBot := false
	if ua == "" {
		packageViewsHeaderObservationsTotal.WithLabelValues("user_agent", "empty").Inc()
	} else {
		if botTokenRE.MatchString(ua) {
			isBot = true
		} else {
			for _, pat := range defaultBotUserAgents {
				if strings.Contains(uaLower, pat) {
					isBot = true
					break
				}
			}
		}
		switch {
		case isBot:
			packageViewsHeaderObservationsTotal.WithLabelValues("user_agent", "bot").Inc()
		case strings.Contains(uaLower, "mozilla/"):
			packageViewsHeaderObservationsTotal.WithLabelValues("user_agent", "browser").Inc()
		default:
			packageViewsHeaderObservationsTotal.WithLabelValues("user_agent", "other").Inc()
		}
	}

	if isBot {
		return false, viewsReasonBotUA
	}
	if sfs == "cross-site" {
		return false, viewsReasonCrossSite
	}
	return true, viewsReasonOK
}

// checkClient evaluates the three coordinated per-client rules atomically for
// a validated (packageID, version) view request.
// Returns (allowed, reason, anonymizedClientHashPrefix).
func (g *viewsGuard) checkClient(remoteAddr, packageID, version string) (bool, string, string) {
	nowNano := g.now().UnixNano()
	addr, ok := parseClientAddr(remoteAddr)
	if !ok {
		packageViewsClientClassificationTotal.WithLabelValues("unknown").Inc()
		if !g.checkUnknownClient(nowNano) {
			return false, viewsReasonUnknownClient, "unknown"
		}
		return true, viewsReasonOK, "unknown"
	}

	addr = addr.Unmap()
	if isBypassAddr(addr) {
		packageViewsClientClassificationTotal.WithLabelValues("private").Inc()
		return true, viewsReasonOK, "private"
	}

	var prefixBytes []byte
	if addr.Is4() {
		packageViewsClientClassificationTotal.WithLabelValues("ipv4").Inc()
		b := addr.As4()
		prefixBytes = b[:]
	} else {
		packageViewsClientClassificationTotal.WithLabelValues("ipv6").Inc()
		masked := netip.PrefixFrom(addr, 64).Masked().Addr().As16()
		prefixBytes = masked[:8]
	}

	ck := g.hashClientPrefix(prefixBytes)
	hashPrefix := hex.EncodeToString(ck[:4])

	pkgUUID, err := uuid.FromString(packageID)
	if err != nil {
		return false, viewsReasonInvalidInput, hashPrefix
	}
	pv := clientPkgVer{
		pkgHash: g.hashField64('p', pkgUUID[:]),
		verHash: g.hashField64('v', []byte(version)),
	}

	now := g.nowRelSec()
	shard := &g.shards[ck[0]%viewsGuardNumShards]
	shard.mu.Lock()

	var clientsDelta, entriesDelta int

	shard.ops++
	if shard.ops%viewsGuardSweepStep == 0 {
		rc, re := sweepExpiredClientsLocked(shard, now, nil)
		clientsDelta -= rc
		entriesDelta -= re
	}

	newEntry := clientViewEntry{
		dedupUntil:  now + g.dedupSecs,
		sweepUntil:  now + g.sweepSecs,
		globalUntil: now + g.globalSecs,
	}

	c, exists := shard.clients[ck]
	if !exists {
		if len(shard.clients) >= shard.maxClients || shard.entries >= shard.maxEntries {
			rc, re := reclaimShardCapacityLocked(shard, now, nil, true, true)
			clientsDelta -= rc
			entriesDelta -= re
			if len(shard.clients) >= shard.maxClients || shard.entries >= shard.maxEntries {
				shard.mu.Unlock()
				g.applyMetricDeltas(clientsDelta, entriesDelta)
				return false, viewsReasonGuardOverflow, hashPrefix
			}
		}

		c = &clientState{
			entries:   map[clientPkgVer]clientViewEntry{pv: newEntry},
			expiresAt: newEntry.globalUntil,
		}
		shard.clients[ck] = c
		shard.entries++
		clientsDelta++
		entriesDelta++
		shard.mu.Unlock()
		g.applyMetricDeltas(clientsDelta, entriesDelta)
		return true, viewsReasonOK, hashPrefix
	}

	// Rule 1: Exact repeat deduplication (do NOT refresh TTL on rejected repeats)
	if entry, ok := c.entries[pv]; ok && now < entry.dedupUntil {
		shard.mu.Unlock()
		g.applyMetricDeltas(clientsDelta, entriesDelta)
		return false, viewsReasonDuplicate, hashPrefix
	}

	// Lazily prune expired entries for this client and compute active rule counts.
	// Because dedupWindow <= globalWindow and versionSweepWindow <= globalWindow,
	// globalUntil is always the entry's maximum expiry.
	var (
		activePkgVersions int
		activeGlobal      int
		inSweep           bool
		inGlobal          bool
		maxExp            uint32
	)
	for k, e := range c.entries {
		if now >= e.globalUntil {
			delete(c.entries, k)
			shard.entries--
			entriesDelta--
			continue
		}
		if e.globalUntil > maxExp {
			maxExp = e.globalUntil
		}
		if now < e.sweepUntil && k.pkgHash == pv.pkgHash {
			if k == pv {
				inSweep = true
			} else {
				activePkgVersions++
			}
		}
		if k == pv {
			inGlobal = true
		} else {
			activeGlobal++
		}
	}

	// Rule 2: Per-package distinct version sweep cap
	if !inSweep && activePkgVersions >= g.limits.maxVersionsPerPackage {
		c.expiresAt = maxExp
		shard.mu.Unlock()
		g.applyMetricDeltas(clientsDelta, entriesDelta)
		return false, viewsReasonVersionSweep, hashPrefix
	}

	// Rule 3: Global client velocity cap (rolling distinct package-versions per globalWindow)
	if !inGlobal && activeGlobal >= g.limits.maxViewsPerClient {
		c.expiresAt = maxExp
		shard.mu.Unlock()
		g.applyMetricDeltas(clientsDelta, entriesDelta)
		return false, viewsReasonClientCap, hashPrefix
	}

	// Enforce shard entry budget before allocating a new entry slot.
	_, existed := c.entries[pv]
	if !existed && shard.entries >= shard.maxEntries {
		rc, re := reclaimShardCapacityLocked(shard, now, &ck, false, true)
		clientsDelta -= rc
		entriesDelta -= re
		if shard.entries >= shard.maxEntries {
			c.expiresAt = maxExp
			shard.mu.Unlock()
			g.applyMetricDeltas(clientsDelta, entriesDelta)
			return false, viewsReasonGuardOverflow, hashPrefix
		}
	}

	c.entries[pv] = newEntry
	if !existed {
		shard.entries++
		entriesDelta++
	}
	if newEntry.globalUntil > maxExp {
		maxExp = newEntry.globalUntil
	}
	c.expiresAt = maxExp
	shard.mu.Unlock()
	g.applyMetricDeltas(clientsDelta, entriesDelta)
	return true, viewsReasonOK, hashPrefix
}

func (g *viewsGuard) applyMetricDeltas(clientsDelta, entriesDelta int) {
	if !g.reportMetrics {
		return
	}
	if clientsDelta != 0 {
		packageViewsGuardActiveClients.Add(float64(clientsDelta))
	}
	if entriesDelta != 0 {
		packageViewsGuardActiveEntries.Add(float64(entriesDelta))
	}
}

// stats returns the current number of tracked clients and entries across all
// shards (primarily for testing and diagnostics).
func (g *viewsGuard) stats() (clients int, entries int) {
	for i := range g.shards {
		shard := &g.shards[i]
		shard.mu.Lock()
		clients += len(shard.clients)
		entries += shard.entries
		shard.mu.Unlock()
	}
	return clients, entries
}

func (g *viewsGuard) hashClientPrefix(prefix []byte) clientKey {
	h := sha256.New()
	_, _ = h.Write(g.hmacKey[:])
	_, _ = h.Write([]byte{'c'})
	_, _ = h.Write(prefix)
	sum := h.Sum(nil)
	var ck clientKey
	copy(ck[:], sum[:len(ck)])
	return ck
}

func (g *viewsGuard) hashField64(domain byte, data []byte) uint64 {
	h := sha256.New()
	_, _ = h.Write(g.hmacKey[:])
	_, _ = h.Write([]byte{domain})
	_, _ = h.Write(data)
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return binary.BigEndian.Uint64(sum[:8])
}

func (g *viewsGuard) checkUnknownClient(now int64) bool {
	cutoff := now - g.limits.globalWindow.Nanoseconds()
	g.unknownMu.Lock()
	defer g.unknownMu.Unlock()

	// Evict timestamps outside the rolling window
	keepIdx := 0
	for keepIdx < len(g.unknownTimestamps) && g.unknownTimestamps[keepIdx] <= cutoff {
		keepIdx++
	}
	if keepIdx > 0 {
		g.unknownTimestamps = append(g.unknownTimestamps[:0], g.unknownTimestamps[keepIdx:]...)
	}

	if len(g.unknownTimestamps) >= g.limits.unknownClientMaxViews {
		return false
	}
	g.unknownTimestamps = append(g.unknownTimestamps, now)
	return true
}

func sweepExpiredClientsLocked(shard *viewsGuardShard, now uint32, skip *clientKey) (removedClients, removedEntries int) {
	for k, c := range shard.clients {
		if skip != nil && k == *skip {
			continue
		}
		if now >= c.expiresAt {
			removedClients++
			n := len(c.entries)
			removedEntries += n
			shard.entries -= n
			delete(shard.clients, k)
		}
	}
	return removedClients, removedEntries
}

// reclaimShardCapacityLocked sweeps expired clients and, if capacity is still
// exhausted, selectively evicts the soonest-expiring single-entry client whose
// dedup window has already passed — all in a single pass over the shard.
func reclaimShardCapacityLocked(
	shard *viewsGuardShard,
	now uint32,
	skip *clientKey,
	needClient bool,
	needEntry bool,
) (removedClients, removedEntries int) {
	var (
		victimKey clientKey
		victimExp uint32
		found     bool
	)
	for k, c := range shard.clients {
		if skip != nil && k == *skip {
			continue
		}
		if now >= c.expiresAt {
			removedClients++
			n := len(c.entries)
			removedEntries += n
			shard.entries -= n
			delete(shard.clients, k)
			continue
		}
		if len(c.entries) != 1 {
			continue
		}
		var only clientViewEntry
		for _, e := range c.entries {
			only = e
		}
		if now < only.dedupUntil {
			continue
		}
		if !found || c.expiresAt < victimExp {
			victimKey = k
			victimExp = c.expiresAt
			found = true
		}
	}
	if found && ((needClient && len(shard.clients) >= shard.maxClients) || (needEntry && shard.entries >= shard.maxEntries)) {
		n := len(shard.clients[victimKey].entries)
		shard.entries -= n
		delete(shard.clients, victimKey)
		removedClients++
		removedEntries += n
	}
	return removedClients, removedEntries
}

func parseClientAddr(remoteAddr string) (netip.Addr, bool) {
	s := strings.TrimSpace(remoteAddr)
	if s == "" {
		return netip.Addr{}, false
	}
	host := s
	if h, _, err := net.SplitHostPort(s); err == nil {
		host = h
	} else if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		host = s[1 : len(s)-1]
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(host))
	if err != nil || !addr.IsValid() {
		return netip.Addr{}, false
	}
	return addr, true
}

func isBypassAddr(addr netip.Addr) bool {
	return addr.IsPrivate() ||
		addr.IsLoopback() ||
		addr.IsUnspecified() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast()
}
