package pkg

import (
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestViewsGuardLimitsValidate(t *testing.T) {
	t.Run("defaults are valid", func(t *testing.T) {
		t.Parallel()
		assert.NoError(t, defaultViewsGuardLimits().validate())
	})

	t.Run("invalid values fail validation", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name   string
			mutate func(*viewsGuardLimits)
		}{
			{"non-positive dedupWindow", func(l *viewsGuardLimits) { l.dedupWindow = 0 }},
			{"negative sweep window", func(l *viewsGuardLimits) { l.versionSweepWindow = -time.Hour }},
			{"dedupWindow exceeds globalWindow", func(l *viewsGuardLimits) { l.dedupWindow = 2 * time.Hour; l.globalWindow = time.Hour }},
			{"versionSweepWindow exceeds globalWindow", func(l *viewsGuardLimits) { l.versionSweepWindow = 48 * time.Hour; l.globalWindow = 24 * time.Hour }},
			{"zero maxVersionsPerPackage", func(l *viewsGuardLimits) { l.maxVersionsPerPackage = 0 }},
			{"zero globalWindow", func(l *viewsGuardLimits) { l.globalWindow = 0 }},
			{"zero maxViewsPerClient", func(l *viewsGuardLimits) { l.maxViewsPerClient = 0 }},
			{"zero maxTrackedClients", func(l *viewsGuardLimits) { l.maxTrackedClients = 0 }},
			{"zero maxTrackedEntries", func(l *viewsGuardLimits) { l.maxTrackedEntries = 0 }},
			{"zero unknownClientMaxViews", func(l *viewsGuardLimits) { l.unknownClientMaxViews = 0 }},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				limits := defaultViewsGuardLimits()
				tc.mutate(&limits)
				assert.Error(t, limits.validate())
				assert.Panics(t, func() { newViewsGuard(limits, withoutGuardMetrics()) })
			})
		}
	})
}

func TestViewsGuardHeaders(t *testing.T) {
	g := newViewsGuard(defaultViewsGuardLimits(), withoutGuardMetrics())

	cases := []struct {
		name         string
		ua           string
		secFetchSite string
		wantAllow    bool
		wantReason   string
	}{
		{"normal browser same-origin", "Mozilla/5.0 Chrome/120.0", "same-origin", true, viewsReasonOK},
		{"normal browser missing Sec-Fetch-Site", "Mozilla/5.0 Safari/605.1", "", true, viewsReasonOK},
		{"Android WebView with CUBOT device model allowed", "Mozilla/5.0 (Linux; Android 13; CUBOT X50 Build/TP1A; wv) AppleWebKit/537.36", "same-origin", true, viewsReasonOK},
		{"empty UA allowed", "", "same-origin", true, viewsReasonOK},
		{"cross-site rejected", "Mozilla/5.0 Chrome/120.0", "cross-site", false, viewsReasonCrossSite},
		{"cross-site case-insensitive", "Mozilla/5.0", "Cross-Site", false, viewsReasonCrossSite},
		{"Googlebot rejected", "Mozilla/5.0 (compatible; Googlebot/2.1)", "same-origin", false, viewsReasonBotUA},
		{"Googlebot-Image rejected", "Googlebot-Image/1.0", "", false, viewsReasonBotUA},
		{"AdsBot-Google rejected", "AdsBot-Google (+http://www.google.com/adsbot.html)", "", false, viewsReasonBotUA},
		{"PetalBot semicolon rejected", "Mozilla/5.0 (compatible; PetalBot; +https://webmaster.petalsearch.com/site/petalbot)", "", false, viewsReasonBotUA},
		{"standalone bot token rejected", "MyCustom Bot 1.0", "", false, viewsReasonBotUA},
		{"headless chrome rejected", "Mozilla/5.0 HeadlessChrome/120.0", "same-origin", false, viewsReasonBotUA},
		{"playwright rejected", "Playwright/1.44", "", false, viewsReasonBotUA},
		{"ai scraper rejected", "ClaudeBot/1.0", "", false, viewsReasonBotUA},
		{"curl rejected", "curl/8.4.0", "", false, viewsReasonBotUA},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest("POST", "/", nil)
			if tc.ua != "" {
				req.Header.Set("User-Agent", tc.ua)
			}
			if tc.secFetchSite != "" {
				req.Header.Set("Sec-Fetch-Site", tc.secFetchSite)
			}
			allow, reason := g.checkHeaders(req)
			assert.Equal(t, tc.wantAllow, allow)
			assert.Equal(t, tc.wantReason, reason)
		})
	}
}

func TestViewsGuardClientRules(t *testing.T) {
	pkg1 := "00000000-0000-0000-0000-000000000001"
	pkg2 := "00000000-0000-0000-0000-000000000002"

	findIPInSameShard := func(t *testing.T, g *viewsGuard, targetShard byte, exclude string) string {
		t.Helper()
		for i := 2; i < 100000; i++ {
			cand := fmt.Sprintf("198.51.%d.%d:", (i>>8)&0xff, i&0xff)
			if cand == exclude {
				continue
			}
			addr, ok := parseClientAddr(cand)
			if !ok {
				continue
			}
			b := addr.As4()
			if g.hashClientPrefix(b[:])[0]%viewsGuardNumShards == targetShard {
				return cand
			}
		}
		t.Fatal("failed to find IP in same shard")
		return ""
	}

	t.Run("dedup window expires and does not refresh on rejected repeat", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
		limits := defaultViewsGuardLimits()
		limits.dedupWindow = 20 * time.Minute
		g := newViewsGuard(limits, withGuardNow(func() time.Time { return now }), withoutGuardMetrics())

		allow, reason, _ := g.checkClient("198.51.100.1:1234", pkg1, "1.0.0")
		assert.True(t, allow)
		assert.Equal(t, viewsReasonOK, reason)

		// Repeat at +10m -> rejected, does NOT extend dedupUntil beyond +20m
		now = now.Add(10 * time.Minute)
		allow, reason, _ = g.checkClient("198.51.100.1:5678", pkg1, "1.0.0")
		assert.False(t, allow)
		assert.Equal(t, viewsReasonDuplicate, reason)

		// Repeat at +19m -> still rejected
		now = now.Add(9 * time.Minute)
		allow, reason, _ = g.checkClient("198.51.100.1:", pkg1, "1.0.0")
		assert.False(t, allow)
		assert.Equal(t, viewsReasonDuplicate, reason)

		// At +21m (1m after original dedupUntil, only 2m after last rejected repeat) -> allowed!
		now = now.Add(2 * time.Minute)
		allow, reason, _ = g.checkClient("198.51.100.1:", pkg1, "1.0.0")
		assert.True(t, allow)
		assert.Equal(t, viewsReasonOK, reason)
	})

	t.Run("per-package distinct version sweep cap", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
		limits := defaultViewsGuardLimits()
		limits.dedupWindow = 10 * time.Minute
		limits.versionSweepWindow = 6 * time.Hour
		limits.maxVersionsPerPackage = 3
		g := newViewsGuard(limits, withGuardNow(func() time.Time { return now }), withoutGuardMetrics())

		for i := 1; i <= 3; i++ {
			allow, reason, _ := g.checkClient("203.0.113.5:", pkg1, fmt.Sprintf("1.0.%d", i))
			assert.True(t, allow)
			assert.Equal(t, viewsReasonOK, reason)
		}

		// 4th distinct version of pkg1 is suppressed as version_sweep
		allow, reason, _ := g.checkClient("203.0.113.5:", pkg1, "1.0.4")
		assert.False(t, allow)
		assert.Equal(t, viewsReasonVersionSweep, reason)

		// Another package pkg2 from the same client is still allowed
		allow, reason, _ = g.checkClient("203.0.113.5:", pkg2, "1.0.0")
		assert.True(t, allow)
		assert.Equal(t, viewsReasonOK, reason)

		// Re-viewing an already-counted version after dedupWindow still succeeds
		now = now.Add(15 * time.Minute)
		allow, reason, _ = g.checkClient("203.0.113.5:", pkg1, "1.0.1")
		assert.True(t, allow)
		assert.Equal(t, viewsReasonOK, reason)

		// After sweep window expires, new versions of pkg1 are allowed again
		now = now.Add(6 * time.Hour)
		allow, reason, _ = g.checkClient("203.0.113.5:", pkg1, "1.0.4")
		assert.True(t, allow)
		assert.Equal(t, viewsReasonOK, reason)
	})

	t.Run("global client velocity cap uses a rolling window", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
		limits := defaultViewsGuardLimits()
		limits.dedupWindow = 20 * time.Minute
		limits.versionSweepWindow = 24 * time.Hour
		limits.globalWindow = 24 * time.Hour
		limits.maxVersionsPerPackage = 10
		limits.maxViewsPerClient = 3
		g := newViewsGuard(limits, withGuardNow(func() time.Time { return now }), withoutGuardMetrics())

		p1 := "00000000-0000-0000-0000-000000000001"
		p2 := "00000000-0000-0000-0000-000000000002"
		p3 := "00000000-0000-0000-0000-000000000003"
		p4 := "00000000-0000-0000-0000-000000000004"

		// Stagger 3 views at 0h, 8h, and 16h
		allow, reason, _ := g.checkClient("198.51.100.50:", p1, "1.0.0")
		assert.True(t, allow)
		assert.Equal(t, viewsReasonOK, reason)

		now = now.Add(8 * time.Hour) // 8h
		allow, reason, _ = g.checkClient("198.51.100.50:", p2, "1.0.0")
		assert.True(t, allow)
		assert.Equal(t, viewsReasonOK, reason)

		now = now.Add(8 * time.Hour) // 16h
		allow, reason, _ = g.checkClient("198.51.100.50:", p3, "1.0.0")
		assert.True(t, allow)
		assert.Equal(t, viewsReasonOK, reason)

		// At 17h, a 4th distinct package-version hits client_cap
		now = now.Add(1 * time.Hour) // 17h
		allow, reason, _ = g.checkClient("198.51.100.50:", p4, "1.0.0")
		assert.False(t, allow)
		assert.Equal(t, viewsReasonClientCap, reason)

		// Already-counted p2 viewed again after dedupWindow is still allowed (not locked out)
		allow, reason, _ = g.checkClient("198.51.100.50:", p2, "1.0.0")
		assert.True(t, allow)
		assert.Equal(t, viewsReasonOK, reason)

		// At 25h (1h after p1 at 0h aged out, well before 16h+24h=40h), p4 is admitted!
		now = now.Add(8 * time.Hour) // 25h
		allow, reason, _ = g.checkClient("198.51.100.50:", p4, "1.0.0")
		assert.True(t, allow)
		assert.Equal(t, viewsReasonOK, reason)
	})

	t.Run("IPv4 /32, IPv6 /64 grouping, and IPv4-mapped IPv6 unmapping", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
		limits := defaultViewsGuardLimits()
		g := newViewsGuard(limits, withGuardNow(func() time.Time { return now }), withoutGuardMetrics())

		// IPv4 and IPv4-mapped IPv6 share the exact same bucket
		allow, _, h1 := g.checkClient("198.51.100.77:1111", pkg1, "1.0.0")
		assert.True(t, allow)
		allow, reason, h2 := g.checkClient("[::ffff:198.51.100.77]:2222", pkg1, "1.0.0")
		assert.False(t, allow)
		assert.Equal(t, viewsReasonDuplicate, reason)
		assert.Equal(t, h1, h2)

		// Distinct IPv4 in same /24 does NOT collide (/32 grouping)
		allow, _, h3 := g.checkClient("198.51.100.78:1111", pkg1, "1.0.0")
		assert.True(t, allow)
		assert.NotEqual(t, h1, h3)

		// Two IPv6 addresses in the same /64 share one bucket
		allow, _, h4 := g.checkClient("[2001:db8:abcd:0012::1]:", pkg1, "2.0.0")
		assert.True(t, allow)
		allow, reason, h5 := g.checkClient("[2001:db8:abcd:0012:ffff:ffff:ffff:ffff]:8080", pkg1, "2.0.0")
		assert.False(t, allow)
		assert.Equal(t, viewsReasonDuplicate, reason)
		assert.Equal(t, h4, h5)

		// Different IPv6 /64 is a separate bucket
		allow, _, h6 := g.checkClient("[2001:db8:abcd:0013::1]:", pkg1, "2.0.0")
		assert.True(t, allow)
		assert.NotEqual(t, h4, h6)
	})

	t.Run("private, loopback, and unspecified IPs bypass per-client caps", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
		limits := defaultViewsGuardLimits()
		limits.maxVersionsPerPackage = 1
		g := newViewsGuard(limits, withGuardNow(func() time.Time { return now }), withoutGuardMetrics())

		for _, addr := range []string{"127.0.0.1:8080", "[::1]:8080", "10.0.0.5:", "192.168.1.10:", "172.16.0.1:", "[fc00::1]:", "0.0.0.0:"} {
			for range 3 {
				allow, reason, prefix := g.checkClient(addr, pkg1, "1.0.0")
				assert.True(t, allow, "expected bypass for %s", addr)
				assert.Equal(t, viewsReasonOK, reason)
				assert.Equal(t, "private", prefix)
			}
		}
		clients, entries := g.stats()
		assert.Equal(t, 0, clients)
		assert.Equal(t, 0, entries)
	})

	t.Run("unknown or malformed IP uses bounded fallback budget", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
		limits := defaultViewsGuardLimits()
		limits.unknownClientMaxViews = 3
		limits.versionSweepWindow = 1 * time.Hour
		limits.globalWindow = 1 * time.Hour
		g := newViewsGuard(limits, withGuardNow(func() time.Time { return now }), withoutGuardMetrics())

		for i := 1; i <= 3; i++ {
			allow, reason, prefix := g.checkClient("", pkg1, fmt.Sprintf("1.0.%d", i))
			assert.True(t, allow)
			assert.Equal(t, viewsReasonOK, reason)
			assert.Equal(t, "unknown", prefix)
		}

		// 4th request with malformed IP hits fallback budget
		allow, reason, prefix := g.checkClient("not-an-ip", pkg1, "1.0.4")
		assert.False(t, allow)
		assert.Equal(t, viewsReasonUnknownClient, reason)
		assert.Equal(t, "unknown", prefix)

		// After globalWindow elapses, fallback budget recovers
		now = now.Add(61 * time.Minute)
		allow, reason, _ = g.checkClient("", pkg1, "1.0.5")
		assert.True(t, allow)
		assert.Equal(t, viewsReasonOK, reason)
	})

	t.Run("client overflow preserves active bots and selectively evicts single-entry post-dedup visitors", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
		limits := defaultViewsGuardLimits()
		limits.maxTrackedClients = viewsGuardNumShards // 1 client per shard
		limits.dedupWindow = 10 * time.Minute
		limits.versionSweepWindow = 1 * time.Hour
		limits.globalWindow = 1 * time.Hour
		limits.maxVersionsPerPackage = 2
		g := newViewsGuard(limits, withGuardNow(func() time.Time { return now }), withoutGuardMetrics())

		ipA := "198.51.100.1:"
		addrA, _ := parseClientAddr(ipA)
		bA := addrA.As4()
		shardA := g.hashClientPrefix(bA[:])[0] % viewsGuardNumShards
		ipB := findIPInSameShard(t, g, shardA, ipA)

		// ipA views 1 version (within dedup window -> protected)
		allow, _, _ := g.checkClient(ipA, pkg1, "1.0.0")
		assert.True(t, allow)

		// ipB arrives while ipA is still within dedup -> guard_overflow
		allow, reason, _ := g.checkClient(ipB, pkg1, "1.0.0")
		assert.False(t, allow)
		assert.Equal(t, viewsReasonGuardOverflow, reason)

		// After ipA's dedupWindow passes (still within 1h globalWindow), single-entry ipA can be selectively evicted for ipB
		now = now.Add(15 * time.Minute)
		allow, reason, _ = g.checkClient(ipB, pkg1, "1.0.0")
		assert.True(t, allow)
		assert.Equal(t, viewsReasonOK, reason)

		// Now ipB becomes a multi-entry client (2 versions) -> must NOT be evicted even after dedup passes!
		allow, _, _ = g.checkClient(ipB, pkg1, "1.0.1")
		assert.True(t, allow)
		now = now.Add(15 * time.Minute)
		allow, reason, _ = g.checkClient(ipA, pkg1, "1.0.0")
		assert.False(t, allow)
		assert.Equal(t, viewsReasonGuardOverflow, reason)

		// ipB is still tracked and blocked from sweeping a 3rd version
		allow, reason, _ = g.checkClient(ipB, pkg1, "1.0.2")
		assert.False(t, allow)
		assert.Equal(t, viewsReasonVersionSweep, reason)

		// Once ipB expires completely, ipA is admitted
		now = now.Add(61 * time.Minute)
		allow, reason, _ = g.checkClient(ipA, pkg1, "1.0.0")
		assert.True(t, allow)
		assert.Equal(t, viewsReasonOK, reason)
	})

	t.Run("shard entry budget enforces fail-closed bound across multi-entry clients", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
		limits := defaultViewsGuardLimits()
		limits.maxTrackedClients = viewsGuardNumShards * 10
		limits.maxTrackedEntries = viewsGuardNumShards * 2 // 2 entries per shard
		limits.dedupWindow = 10 * time.Minute
		limits.versionSweepWindow = 1 * time.Hour
		limits.globalWindow = 1 * time.Hour
		limits.maxVersionsPerPackage = 5
		limits.maxViewsPerClient = 10
		g := newViewsGuard(limits, withGuardNow(func() time.Time { return now }), withoutGuardMetrics())

		ipA := "198.51.100.1:"
		addrA, _ := parseClientAddr(ipA)
		bA := addrA.As4()
		shardA := g.hashClientPrefix(bA[:])[0] % viewsGuardNumShards
		ipB := findIPInSameShard(t, g, shardA, ipA)

		// ipA consumes both entry slots on shardA
		allow, _, _ := g.checkClient(ipA, pkg1, "1.0.0")
		assert.True(t, allow)
		allow, _, _ = g.checkClient(ipA, pkg1, "1.0.1")
		assert.True(t, allow)

		// 3rd entry from ipA hits shard entry budget (guard_overflow)
		allow, reason, _ := g.checkClient(ipA, pkg1, "1.0.2")
		assert.False(t, allow)
		assert.Equal(t, viewsReasonGuardOverflow, reason)

		// New client ipB on same shard also hits guard_overflow (ipA has 2 entries so not evicted)
		now = now.Add(15 * time.Minute)
		allow, reason, _ = g.checkClient(ipB, pkg1, "1.0.0")
		assert.False(t, allow)
		assert.Equal(t, viewsReasonGuardOverflow, reason)

		// Once ipA expires, ipB is admitted
		now = now.Add(61 * time.Minute)
		allow, reason, _ = g.checkClient(ipB, pkg1, "1.0.0")
		assert.True(t, allow)
		assert.Equal(t, viewsReasonOK, reason)
	})

	t.Run("periodic amortized sweep evicts expired clients every 64 ops", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
		limits := defaultViewsGuardLimits()
		limits.dedupWindow = 10 * time.Minute
		limits.versionSweepWindow = 1 * time.Hour
		limits.globalWindow = 1 * time.Hour
		g := newViewsGuard(limits, withGuardNow(func() time.Time { return now }), withoutGuardMetrics())

		ipA := "198.51.100.1:"
		addrA, _ := parseClientAddr(ipA)
		bA := addrA.As4()
		shardA := g.hashClientPrefix(bA[:])[0] % viewsGuardNumShards
		ipB := findIPInSameShard(t, g, shardA, ipA)

		// ipA records a view and then expires
		allow, _, _ := g.checkClient(ipA, pkg1, "1.0.0")
		assert.True(t, allow)
		now = now.Add(61 * time.Minute)

		// Drive viewsGuardSweepStep ops on ipB in the same shard without hitting capacity
		for range viewsGuardSweepStep {
			g.checkClient(ipB, pkg1, "1.0.0")
		}

		// Periodic sweep should have evicted expired ipA, leaving only ipB
		clients, entries := g.stats()
		assert.Equal(t, 1, clients)
		assert.Equal(t, 1, entries)
	})

	t.Run("concurrent access is race-free", func(t *testing.T) {
		t.Parallel()
		limits := defaultViewsGuardLimits()
		limits.maxTrackedClients = 1000
		limits.maxTrackedEntries = 10000
		g := newViewsGuard(limits, withoutGuardMetrics())

		var wg sync.WaitGroup
		for worker := range 8 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := range 200 {
					ip := fmt.Sprintf("198.51.%d.%d:", id, i%50)
					ver := fmt.Sprintf("1.0.%d", i%15)
					g.checkClient(ip, pkg1, ver)
				}
			}(worker)
		}
		wg.Wait()
	})
}

func BenchmarkViewsGuardHighCardinality(b *testing.B) {
	limits := defaultViewsGuardLimits()
	g := newViewsGuard(limits, withoutGuardMetrics())

	pkgID := "00000000-0000-0000-0000-000000000001"
	var mBefore, mAfter runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&mBefore)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ip := fmt.Sprintf("198.%d.%d.%d:", (i>>16)&0xff, (i>>8)&0xff, i&0xff)
		g.checkClient(ip, pkgID, "1.0.0")
	}
	b.StopTimer()

	runtime.GC()
	runtime.ReadMemStats(&mAfter)
	clients, entries := g.stats()
	var allocBytes uint64
	if mAfter.HeapAlloc > mBefore.HeapAlloc {
		allocBytes = mAfter.HeapAlloc - mBefore.HeapAlloc
	}
	b.ReportMetric(float64(clients), "clients")
	b.ReportMetric(float64(entries), "entries")
	if clients > 0 {
		b.ReportMetric(float64(allocBytes)/float64(clients), "heap_B/client")
	}
}

func BenchmarkViewsGuardWorstCaseMemory(b *testing.B) {
	// Exercise adversarial multi-entry clients with maximum-length 256B versions
	// hitting MaxViewsPerClient (300 entries/client) to measure the worst-case
	// memory footprint against MaxTrackedEntries (2M).
	const entriesPerClient = defaultMaxViewsPerClient
	longVerPrefix := strings.Repeat("v", 248)

	limits := defaultViewsGuardLimits()
	limits.maxVersionsPerPackage = entriesPerClient
	g := newViewsGuard(limits, withoutGuardMetrics())

	pkgID := "00000000-0000-0000-0000-000000000001"
	var mBefore, mAfter runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&mBefore)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		clientIdx := i / entriesPerClient
		verIdx := i % entriesPerClient
		ip := fmt.Sprintf("198.%d.%d.%d:", (clientIdx>>16)&0xff, (clientIdx>>8)&0xff, clientIdx&0xff)
		ver := fmt.Sprintf("%s-%07d", longVerPrefix, verIdx)
		g.checkClient(ip, pkgID, ver)
	}
	b.StopTimer()

	runtime.GC()
	runtime.ReadMemStats(&mAfter)
	clients, entries := g.stats()
	var allocBytes uint64
	if mAfter.HeapAlloc > mBefore.HeapAlloc {
		allocBytes = mAfter.HeapAlloc - mBefore.HeapAlloc
	}
	b.ReportMetric(float64(clients), "clients")
	b.ReportMetric(float64(entries), "entries")
	b.ReportMetric(float64(allocBytes)/(1024*1024), "heap_MB")
	if entries > 0 {
		b.ReportMetric(float64(allocBytes)/float64(entries), "heap_B/entry")
	}
}
