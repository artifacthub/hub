package pkg

import (
	"context"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/artifacthub/hub/internal/hub"
	"github.com/artifacthub/hub/internal/tests"
	"github.com/artifacthub/hub/internal/util"
	"github.com/jackc/pgconn"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
)

func TestMain(m *testing.M) {
	zerolog.SetGlobalLevel(zerolog.Disabled)
	os.Exit(m.Run())
}

func TestViewsTracker(t *testing.T) {
	package1ID := "00000000-0000-0000-0000-000000000001"
	package2ID := "00000000-0000-0000-0000-000000000002"
	version := "1.0.0"

	t.Run("invalid input for TrackView", func(t *testing.T) {
		t.Parallel()
		db := &tests.DBMock{}
		vt := NewViewsTracker(db)

		testCases := []struct {
			name      string
			packageID string
			version   string
		}{
			{"invalid uuid", "invalid", version},
			{"empty version", package1ID, ""},
			{"oversized version", package1ID, strings.Repeat("a", MaxViewVersionLength+1)},
			{"nul byte in version", package1ID, "1.0.0\x00beta"},
			{"newline in version", package1ID, "1.0.0\n"},
			{"del char in version", package1ID, "1.0.0\x7f"},
		}
		for _, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				err := vt.TrackView(tc.packageID, tc.version)
				assert.ErrorIs(t, err, hub.ErrInvalidInput)
			})
		}
	})

	t.Run("valid edge-case versions and canonical UUID", func(t *testing.T) {
		t.Parallel()
		db := &tests.DBMock{}
		fixedTime := time.Date(2026, 12, 3, 23, 30, 0, 0, time.FixedZone("UTC+2", 2*3600))
		// 23:30 UTC+2 is 21:30 UTC (same UTC date 2026-12-03)
		day := "2026-12-03"
		maxLenVer := strings.Repeat("v", MaxViewVersionLength)
		db.On("Exec", mock.Anything, updatePackagesViewsDBQ,
			util.DBLockKeyUpdatePackagesViews,
			[]byte(fmt.Sprintf(
				`[["%s","1.0.0##build+meta%%20","%s",1],["%s","%s","%s",1]]`,
				package1ID, day, package1ID, maxLenVer, day,
			)),
		).Return(nil)

		vt := NewViewsTracker(db, WithNow(func() time.Time { return fixedTime }))
		assert.NoError(t, vt.TrackView(strings.ToUpper(package1ID), "1.0.0##build+meta%20"))
		assert.NoError(t, vt.TrackView(package1ID, maxLenVer))
		assert.NoError(t, vt.flush())
		db.AssertExpectations(t)
	})

	t.Run("UTC day boundary", func(t *testing.T) {
		t.Parallel()
		db := &tests.DBMock{}
		// 23:30 UTC-2 is 01:30 UTC next day!
		now := time.Date(2026, 12, 3, 23, 30, 0, 0, time.FixedZone("UTC-2", -2*3600))
		clock := func() time.Time { return now }

		db.On("Exec", mock.Anything, updatePackagesViewsDBQ,
			util.DBLockKeyUpdatePackagesViews,
			[]byte(fmt.Sprintf(
				`[["%s","1.0.0","2026-12-04",1],["%s","1.0.0","2026-12-05",1]]`,
				package1ID, package1ID,
			)),
		).Return(nil)

		vt := NewViewsTracker(db, WithNow(clock))
		assert.NoError(t, vt.TrackView(package1ID, version))
		now = now.Add(24 * time.Hour)
		assert.NoError(t, vt.TrackView(package1ID, version))
		assert.NoError(t, vt.flush())
		db.AssertExpectations(t)
	})

	t.Run("custom flushing frequency", func(t *testing.T) {
		t.Parallel()
		db := &tests.DBMock{}

		vt := NewViewsTracker(db, WithFlushFrequency(2*time.Second))
		assert.NotNil(t, vt)
		assert.Equal(t, 2*time.Second, vt.flushFrequency)
	})

	t.Run("overflow drops new keys while allowing increments on existing keys", func(t *testing.T) {
		t.Parallel()
		db := &tests.DBMock{}
		fixedTime := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
		db.On("Exec", mock.Anything, updatePackagesViewsDBQ,
			util.DBLockKeyUpdatePackagesViews,
			[]byte(fmt.Sprintf(
				`[["%s","1.0.0","2026-12-03",2],["%s","2.0.0","2026-12-03",1]]`,
				package1ID, package1ID,
			)),
		).Return(nil)

		vt := NewViewsTracker(db, WithMaxPendingKeys(2), WithNow(func() time.Time { return fixedTime }))
		assert.NoError(t, vt.TrackView(package1ID, "1.0.0"))
		assert.NoError(t, vt.TrackView(package1ID, "2.0.0"))
		// Existing key still increments
		assert.NoError(t, vt.TrackView(package1ID, "1.0.0"))
		// Third distinct key overflows
		assert.ErrorIs(t, vt.TrackView(package1ID, "3.0.0"), hub.ErrViewsTrackerOverflow)
		assert.NoError(t, vt.flush())
		db.AssertExpectations(t)
	})

	t.Run("nothing to flush", func(t *testing.T) {
		t.Parallel()
		db := &tests.DBMock{}
		ctx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup

		vt := NewViewsTracker(db)
		wg.Add(1)
		go vt.Flusher(ctx, &wg)
		cancel()
		wg.Wait()
		db.AssertExpectations(t)
	})

	t.Run("ctx cancelled, flush and stop with timeout context", func(t *testing.T) {
		t.Parallel()
		db := &tests.DBMock{}
		fixedTime := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
		db.On("Exec",
			mock.MatchedBy(func(ctx context.Context) bool {
				_, ok := ctx.Deadline()
				return ok
			}),
			updatePackagesViewsDBQ,
			util.DBLockKeyUpdatePackagesViews,
			[]byte(fmt.Sprintf(`[["%s","1.0.0","2026-12-03",1]]`, package1ID)),
		).Return(nil)
		ctx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup

		vt := NewViewsTracker(db, WithFlushTimeout(5*time.Second), WithNow(func() time.Time { return fixedTime }))
		wg.Add(1)
		go vt.Flusher(ctx, &wg)
		assert.Nil(t, vt.TrackView(package1ID, version))
		cancel()
		wg.Wait()
		db.AssertExpectations(t)
	})

	t.Run("ambiguous db error drops batch without requeue", func(t *testing.T) {
		t.Parallel()
		db := &tests.DBMock{}
		fixedTime := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
		db.On("Exec", mock.Anything, updatePackagesViewsDBQ,
			util.DBLockKeyUpdatePackagesViews,
			[]byte(fmt.Sprintf(`[["%s","1.0.0","2026-12-03",1]]`, package1ID)),
		).Return(tests.ErrFakeDB).Once()

		vt := NewViewsTracker(db, WithNow(func() time.Time { return fixedTime }))
		assert.NoError(t, vt.TrackView(package1ID, version))
		assert.ErrorIs(t, vt.flush(), tests.ErrFakeDB)
		// Batch was dropped, so a subsequent flush is a no-op
		assert.NoError(t, vt.flush())
		db.AssertExpectations(t)
	})

	t.Run("timeout db error is ambiguous and not requeued", func(t *testing.T) {
		t.Parallel()
		db := &tests.DBMock{}
		fixedTime := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
		db.On("Exec", mock.Anything, updatePackagesViewsDBQ,
			util.DBLockKeyUpdatePackagesViews,
			[]byte(fmt.Sprintf(`[["%s","1.0.0","2026-12-03",1]]`, package1ID)),
		).Return(context.DeadlineExceeded).Once()

		vt := NewViewsTracker(db, WithNow(func() time.Time { return fixedTime }))
		assert.NoError(t, vt.TrackView(package1ID, version))
		assert.ErrorIs(t, vt.flush(), context.DeadlineExceeded)
		assert.NoError(t, vt.flush())
		db.AssertExpectations(t)
	})

	t.Run("retryable pre-commit error requeues batch and succeeds on retry", func(t *testing.T) {
		t.Parallel()
		db := &tests.DBMock{}
		fixedTime := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
		dialErr := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
		expectedPayload := []byte(fmt.Sprintf(`[["%s","1.0.0","2026-12-03",1]]`, package1ID))

		db.On("Exec", mock.Anything, updatePackagesViewsDBQ,
			util.DBLockKeyUpdatePackagesViews, expectedPayload,
		).Return(dialErr).Once()
		db.On("Exec", mock.Anything, updatePackagesViewsDBQ,
			util.DBLockKeyUpdatePackagesViews, expectedPayload,
		).Return(nil).Once()

		vt := NewViewsTracker(db, WithMaxFlushRetries(2), WithNow(func() time.Time { return fixedTime }))
		assert.NoError(t, vt.TrackView(package1ID, version))
		assert.ErrorIs(t, vt.flush(), syscall.ECONNREFUSED)
		assert.NoError(t, vt.flush())
		// Subsequent flush has nothing pending
		assert.NoError(t, vt.flush())
		db.AssertExpectations(t)
	})

	t.Run("retryable pg error drops after max retries exhausted", func(t *testing.T) {
		t.Parallel()
		db := &tests.DBMock{}
		fixedTime := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
		pgErr := &pgconn.PgError{Code: "53300", Message: "too many connections"}
		expectedPayload := []byte(fmt.Sprintf(`[["%s","1.0.0","2026-12-03",1]]`, package1ID))

		// Initial attempt + 1 retry = 2 Exec calls total; second failure exhausts retries
		db.On("Exec", mock.Anything, updatePackagesViewsDBQ,
			util.DBLockKeyUpdatePackagesViews, expectedPayload,
		).Return(pgErr).Twice()

		vt := NewViewsTracker(db, WithMaxFlushRetries(1), WithNow(func() time.Time { return fixedTime }))
		assert.NoError(t, vt.TrackView(package1ID, version))
		assert.Error(t, vt.flush()) // retryCount becomes 1, requeued
		assert.Error(t, vt.flush()) // retryCount == maxFlushRetries, dropped
		assert.NoError(t, vt.flush())
		db.AssertExpectations(t)
	})

	t.Run("shutdown retryable error drops batch instead of requeuing", func(t *testing.T) {
		t.Parallel()
		db := &tests.DBMock{}
		fixedTime := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
		dialErr := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
		expectedPayload := []byte(fmt.Sprintf(`[["%s","1.0.0","2026-12-03",1]]`, package1ID))

		db.On("Exec", mock.Anything, updatePackagesViewsDBQ,
			util.DBLockKeyUpdatePackagesViews, expectedPayload,
		).Return(dialErr).Once()

		before := testutil.ToFloat64(viewsTrackerFlushDropped.WithLabelValues("shutdown_error"))
		vt := NewViewsTracker(db, WithNow(func() time.Time { return fixedTime }))
		ctx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		wg.Add(1)
		go vt.Flusher(ctx, &wg)

		assert.NoError(t, vt.TrackView(package1ID, version))
		cancel()
		wg.Wait()

		after := testutil.ToFloat64(viewsTrackerFlushDropped.WithLabelValues("shutdown_error"))
		assert.Equal(t, before+1, after)
		// Nothing left requeued in memory
		assert.NoError(t, vt.flush())
		db.AssertExpectations(t)
	})

	t.Run("some package views flushed by timer successfully", func(t *testing.T) {
		t.Parallel()
		db := &tests.DBMock{}
		fixedTime := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
		flushed := make(chan struct{}, 1)
		db.On("Exec", mock.Anything, updatePackagesViewsDBQ,
			util.DBLockKeyUpdatePackagesViews,
			[]byte(fmt.Sprintf(`[["%s","1.0.0","2026-12-03",2],["%s","1.0.0","2026-12-03",1]]`, package1ID, package2ID)),
		).Run(func(args mock.Arguments) {
			flushed <- struct{}{}
		}).Return(nil)
		ctx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup

		vt := NewViewsTracker(db, WithFlushFrequency(100*time.Millisecond), WithNow(func() time.Time { return fixedTime }))
		wg.Add(1)
		go vt.Flusher(ctx, &wg)
		assert.Nil(t, vt.TrackView(package1ID, version))
		assert.Nil(t, vt.TrackView(package1ID, version))
		assert.Nil(t, vt.TrackView(package2ID, version))
		select {
		case <-flushed:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for timer flush")
		}
		cancel()
		wg.Wait()
		db.AssertExpectations(t)
	})
}
