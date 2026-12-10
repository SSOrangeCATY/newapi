package model

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const LegacySubscriptionGroupPrefix = "ptsub-"
const nativeSubscriptionScale = 100_000_000

var (
	ErrLegacySubscriptionUnavailable = errors.New("legacy subscription entitlement unavailable")
	ErrLegacySubscriptionExhausted   = errors.New("legacy subscription window exhausted")
	ErrLegacySubscriptionReplay      = errors.New("conflicting legacy subscription request")
)

func IsLegacySubscriptionGroup(group string) bool {
	return strings.HasPrefix(group, LegacySubscriptionGroupPrefix)
}

func LegacySubscriptionWindowsEnabled() bool {
	if os.Getenv("PTCRYS_LEGACY_SUBSCRIPTION_WINDOWS") != "enabled" || !common.FinancialPostgresAuthority() || !common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		return false
	}
	common.OptionMapRWMutex.RLock()
	defer common.OptionMapRWMutex.RUnlock()
	return common.QuotaPerUnit == nativeSubscriptionScale
}

type LegacyEntitlement struct {
	ID            int64
	UserID        int
	SourceGroupID int64
	GroupKey      string
	Status        string
	StartsAt      time.Time
	ExpiresAt     time.Time
	DailyLimit    *int64
	WeeklyLimit   *int64
	MonthlyLimit  *int64
	DailyStart    *time.Time
	WeeklyStart   *time.Time
	MonthlyStart  *time.Time
	DailyUsed     int64
	WeeklyUsed    int64
	MonthlyUsed   int64
}

func (LegacyEntitlement) TableName() string { return "ptcrys_legacy_subscriptions" }

type LegacyEntitlementReservation struct {
	ID             int64
	RequestKey     string
	SubscriptionID int64
	UserID         int
	State          string
	InitialUnits   int64
	Reserved       int64
	Actual         *int64
	DailyStart     time.Time
	WeeklyStart    time.Time
	MonthlyStart   time.Time
}

func (LegacyEntitlementReservation) TableName() string {
	return "ptcrys_legacy_subscription_deliveries"
}

// The deployed legacy instance schedules in Asia/Shanghai. This compatibility
// scope is specific to that UTC+08:00 source (no DST in the supported life of a
// migrated plan). Do not reinterpret UTC stamps in the local OS timezone.
var legacyChina = time.FixedZone("Asia/Shanghai", 8*3600)

func legacyDayStart(t time.Time) time.Time {
	l := t.In(legacyChina)
	return time.Date(l.Year(), l.Month(), l.Day(), 0, 0, 0, 0, legacyChina)
}
func (s *LegacyEntitlement) oneTimeDay() bool {
	return !s.ExpiresAt.After(s.StartsAt.In(legacyChina).AddDate(0, 0, 1))
}
func (s *LegacyEntitlement) legacyAnchor(p time.Time) time.Time {
	l := legacyDayStart(s.StartsAt)
	if l.Before(s.StartsAt) && p.Equal(l) {
		return s.StartsAt
	}
	return p
}
func (s *LegacyEntitlement) resetAt(p *time.Time, d time.Duration) *time.Time {
	if p == nil {
		return nil
	}
	v := s.legacyAnchor(*p).Add(d)
	return &v
}
func (s *LegacyEntitlement) DailyResetAt() *time.Time {
	if s.DailyStart == nil {
		return nil
	}
	t := s.ExpiresAt
	if !s.oneTimeDay() {
		t = legacyDayStart(*s.DailyStart).AddDate(0, 0, 1)
	}
	return &t
}
func (s *LegacyEntitlement) WeeklyResetAt() *time.Time {
	return s.resetAt(s.WeeklyStart, 7*24*time.Hour)
}
func (s *LegacyEntitlement) MonthlyResetAt() *time.Time {
	return s.resetAt(s.MonthlyStart, 30*24*time.Hour)
}

func (s *LegacyEntitlement) movePeriod(p **time.Time, used *int64, forTime time.Time, period time.Duration) bool {
	anchor := s.legacyAnchor(**p)
	next := anchor.Add(period)
	if next.After(forTime) || !next.Before(s.ExpiresAt) {
		return false
	}
	v := anchor.Add(forTime.Sub(anchor) / period * period)
	if v.After(**p) {
		*p = &v
		*used = 0
		return true
	}
	return false
}
func (s *LegacyEntitlement) ActiveAt(t time.Time) bool {
	return s.Status == "active" && !t.Before(s.StartsAt) && t.Before(s.ExpiresAt)
}

// ProjectWindows preserves original boundaries; it is non-mutating for callers
// that use a copy (usage queries). Admission passes activate=true under row lock.
func (s *LegacyEntitlement) ProjectWindows(t time.Time, activate bool) bool {
	if !s.ActiveAt(t) {
		return false
	}
	day := legacyDayStart(t)
	if s.DailyStart == nil && s.WeeklyStart == nil && s.MonthlyStart == nil {
		if !activate {
			return false
		}
		s.DailyStart = &day
		s.WeeklyStart = &t
		s.MonthlyStart = &t
		return true
	}
	if s.DailyStart == nil || s.WeeklyStart == nil || s.MonthlyStart == nil {
		return false
	}
	d := false
	if !s.oneTimeDay() && day.After(legacyDayStart(*s.DailyStart)) {
		s.DailyStart = &day
		s.DailyUsed = 0
		d = true
	}
	w := s.movePeriod(&s.WeeklyStart, &s.WeeklyUsed, t, 7*24*time.Hour)
	m := s.movePeriod(&s.MonthlyStart, &s.MonthlyUsed, t, 30*24*time.Hour)
	return d || w || m
}

func LegacyEntitlementByGroup(tx *gorm.DB, user int, group string) (*LegacyEntitlement, error) {
	var s LegacyEntitlement
	err := tx.Where("user_id=? AND group_key=?", user, group).First(&s).Error
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func nativeEntitlementTime(tx *gorm.DB) (t time.Time, err error) {
	err = tx.Raw("SELECT CURRENT_TIMESTAMP").Scan(&t).Error
	return
}
func validLegacyRequest(sec string, units int64) bool {
	return len(sec) > 0 && len(sec) <= 96 && units >= 0 && units <= common.MaxWalletQuota
}
func withLegacyLedger(action func(*gorm.DB) error) error {
	if DB == nil || !LegacySubscriptionWindowsEnabled() {
		return ErrLegacySubscriptionUnavailable
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return DB.WithContext(ctx).Transaction(action)
}

func ReserveLegacyEntitlement(user int, group, key string, units int64) (int64, error) {
	if user <= 0 || !IsLegacySubscriptionGroup(group) || !validLegacyRequest(key, units) {
		return 0, ErrLegacySubscriptionUnavailable
	}
	var entitlement int64
	err := withLegacyLedger(func(tx *gorm.DB) error {
		var s LegacyEntitlement
		// Lock the entitlement before examining hold totals; concurrent
		// reserves, reset maintenance and settlement serialize per group.
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("user_id=? AND group_key=?", user, group).First(&s).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrLegacySubscriptionUnavailable
			}
			return err
		}
		var previous LegacyEntitlementReservation
		existing := tx.Where("request_key=?", key).First(&previous).Error
		if existing == nil {
			return ErrLegacySubscriptionReplay
		} // Never run a second upstream request on an existing hold.
		if !errors.Is(existing, gorm.ErrRecordNotFound) {
			return existing
		}
		at, err := nativeEntitlementTime(tx)
		if err != nil {
			return err
		}
		if !s.ActiveAt(at) {
			return ErrLegacySubscriptionUnavailable
		}
		if s.ProjectWindows(at, true) {
			if err := saveLegacyWindows(tx, &s); err != nil {
				return err
			}
		}
		if s.DailyStart == nil || s.WeeklyStart == nil || s.MonthlyStart == nil {
			return ErrLegacySubscriptionUnavailable
		}
		if err := legacyHeadroom(tx, &s, units); err != nil {
			return err
		}
		r := LegacyEntitlementReservation{RequestKey: key, SubscriptionID: s.ID, UserID: user, State: "reserved", InitialUnits: units, Reserved: units,
			DailyStart: *s.DailyStart, WeeklyStart: *s.WeeklyStart, MonthlyStart: *s.MonthlyStart}
		entitlement = s.ID
		return tx.Create(&r).Error
	})
	return entitlement, err
}

func saveLegacyWindows(tx *gorm.DB, s *LegacyEntitlement) error {
	return tx.Model(&LegacyEntitlement{}).Where("id=?", s.ID).Updates(map[string]any{
		"daily_start": s.DailyStart, "weekly_start": s.WeeklyStart, "monthly_start": s.MonthlyStart,
		"daily_used": s.DailyUsed, "weekly_used": s.WeeklyUsed, "monthly_used": s.MonthlyUsed}).Error
}

func legacyHeadroom(tx *gorm.DB, s *LegacyEntitlement, units int64) error {
	var inFlight [3]int64
	q := tx.Raw(`SELECT COALESCE(SUM(CASE WHEN daily_start=? THEN reserved ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN weekly_start=? THEN reserved ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN monthly_start=? THEN reserved ELSE 0 END),0)
		FROM ptcrys_legacy_subscription_deliveries WHERE subscription_id=? AND state='reserved'`, s.DailyStart, s.WeeklyStart, s.MonthlyStart, s.ID)
	if err := q.Row().Scan(&inFlight[0], &inFlight[1], &inFlight[2]); err != nil {
		return err
	}
	for i, p := range []*int64{s.DailyLimit, s.WeeklyLimit, s.MonthlyLimit} {
		if p == nil {
			continue
		}
		used := [3]int64{s.DailyUsed, s.WeeklyUsed, s.MonthlyUsed}[i]
		remaining := *p - used - inFlight[i]
		if remaining <= 0 || units > remaining {
			return ErrLegacySubscriptionExhausted
		}
	}
	return nil
}

func LegacyEntitlementAdjust(key string, user int, change int64) error {
	if change == 0 {
		return nil
	}
	if !validLegacyRequest(key, 0) || change < -common.MaxWalletQuota || change > common.MaxWalletQuota {
		return ErrLegacySubscriptionReplay
	}
	return withLegacyLedger(func(tx *gorm.DB) error {
		s, r, err := lockLegacyDelivery(tx, key, user)
		if err != nil {
			return err
		}
		if r.State != "reserved" || r.Reserved+change < r.InitialUnits || r.Reserved+change > common.MaxWalletQuota {
			return ErrLegacySubscriptionReplay
		}
		if change > 0 {
			if !sameLegacyWindows(s, r) {
				return ErrLegacySubscriptionExhausted
			}
			if err := legacyHeadroom(tx, s, change); err != nil {
				return err
			}
		}
		return tx.Model(r).Update("reserved", r.Reserved+change).Error
	})
}

func lockLegacyDelivery(tx *gorm.DB, key string, user int) (s *LegacyEntitlement, r *LegacyEntitlementReservation, err error) {
	s = &LegacyEntitlement{}
	r = &LegacyEntitlementReservation{}
	if err = tx.Where("request_key=? AND user_id=?", key, user).First(r).Error; err != nil {
		return
	}
	if err = tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND user_id=?", r.SubscriptionID, user).First(s).Error; err != nil {
		return
	}
	err = tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", r.ID).First(r).Error
	return
}

func sameLegacyWindows(s *LegacyEntitlement, r *LegacyEntitlementReservation) bool {
	return s.DailyStart != nil && s.WeeklyStart != nil && s.MonthlyStart != nil && s.DailyStart.Equal(r.DailyStart) && s.WeeklyStart.Equal(r.WeeklyStart) && s.MonthlyStart.Equal(r.MonthlyStart)
}

// Settlement keeps the funding source and counters pinned to the original
// windows. An in-flight request may finish after a new day; its exact charge
// remains in the receipt and never consumes the replacement day's allowance.
func FinishLegacyEntitlement(key string, user int, actual int64, release bool) error {
	if !validLegacyRequest(key, actual) {
		return ErrLegacySubscriptionReplay
	}
	return withLegacyLedger(func(tx *gorm.DB) error {
		s, r, err := lockLegacyDelivery(tx, key, user)
		if err != nil {
			return err
		}
		if release {
			if r.State == "released" {
				return nil
			}
			if r.State != "reserved" {
				return ErrLegacySubscriptionReplay
			}
			return tx.Model(r).Updates(map[string]any{"state": "released", "reserved": 0}).Error
		}
		if r.State == "settled" && r.Actual != nil && *r.Actual == actual {
			return nil
		}
		if r.State != "reserved" {
			return ErrLegacySubscriptionReplay
		}
		for i, window := range []*time.Time{s.DailyStart, s.WeeklyStart, s.MonthlyStart} {
			used := [3]*int64{&s.DailyUsed, &s.WeeklyUsed, &s.MonthlyUsed}[i]
			pinned := [3]time.Time{r.DailyStart, r.WeeklyStart, r.MonthlyStart}[i]
			if window != nil && window.Equal(pinned) {
				if *used > common.MaxWalletQuota-actual {
					return ErrLegacySubscriptionReplay
				}
				*used += actual
			}
		}
		if err := saveLegacyWindows(tx, s); err != nil {
			return err
		}
		return tx.Model(r).Updates(map[string]any{"state": "settled", "actual": actual, "reserved": 0}).Error
	})
}
