package model

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLegacySubscriptionWindowsKeepShanghaiAndPeriodicAnchors(t *testing.T) {
	start := time.Date(2026, 12, 1, 17, 20, 15, 0, legacyChina)
	day := legacyDayStart(start)
	s := LegacyEntitlement{StartsAt: start, ExpiresAt: start.Add(43 * 24 * time.Hour), Status: "active", DailyStart: &day, WeeklyStart: &day, MonthlyStart: &day, DailyUsed: 11, WeeklyUsed: 31, MonthlyUsed: 101}
	w := start.Add(7 * 24 * time.Hour)
	m := start.Add(30 * 24 * time.Hour)
	require.NotNil(t, s.WeeklyResetAt())
	require.NotNil(t, s.MonthlyResetAt())
	assert.True(t, s.WeeklyResetAt().Equal(w))
	assert.True(t, s.MonthlyResetAt().Equal(m))
	require.True(t, s.ProjectWindows(w.Add(-time.Second).UTC(), true))
	assert.EqualValues(t, 0, s.DailyUsed)
	assert.EqualValues(t, 31, s.WeeklyUsed)
	assert.EqualValues(t, 101, s.MonthlyUsed)
	require.True(t, s.ProjectWindows(w, true))
	assert.True(t, s.WeeklyStart.Equal(w))
	assert.EqualValues(t, 0, s.WeeklyUsed)
	require.True(t, s.ProjectWindows(m, true))
	assert.True(t, s.MonthlyStart.Equal(m))
	assert.EqualValues(t, 0, s.MonthlyUsed)
	assert.False(t, s.ProjectWindows(s.ExpiresAt, true))
}

func TestLegacySubscriptionWindowsOneDayDoesNotRefillAtMidnight(t *testing.T) {
	start := time.Date(2026, 12, 1, 23, 30, 0, 0, legacyChina)
	day := legacyDayStart(start)
	l := LegacyEntitlement{StartsAt: start, ExpiresAt: start.Add(12 * time.Hour), Status: "active", DailyStart: &day, WeeklyStart: &start, MonthlyStart: &start, DailyUsed: 600}
	midnight := day.Add(24 * time.Hour)
	require.True(t, l.ActiveAt(midnight))
	assert.False(t, l.ProjectWindows(midnight, true))
	assert.EqualValues(t, 600, l.DailyUsed)
	assert.True(t, l.DailyResetAt().Equal(l.ExpiresAt))
	l2 := LegacyEntitlement{StartsAt: start, ExpiresAt: start.Add(6 * 24 * time.Hour), Status: "active"}
	assert.False(t, l2.ProjectWindows(midnight, false), "a read should not activate an unused plan")
	require.True(t, l2.ProjectWindows(midnight, true))
	assert.True(t, l2.DailyStart.Equal(midnight))
	assert.True(t, l2.WeeklyStart.Equal(midnight))
	assert.True(t, l2.MonthlyStart.Equal(midnight))
	assert.False(t, l2.ActiveAt(start.Add(-time.Second)))
}
