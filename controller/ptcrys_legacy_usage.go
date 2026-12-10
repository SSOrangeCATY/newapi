package controller

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
)

var (
	errUsageKeyNotAuthorized = errors.New("usage key not authorized")
	errUsageWalletNotAllowed = errors.New("key has no wallet read permission")
	errUsageUnsupportedPlan  = errors.New("subscription does not have a verified legacy usage mapping")
)

// Compatibility is deliberately opt-in. A site-level setting never grants
// an individual API key wallet access.
func ptcrysLegacyUsageConfigured() bool {
	return os.Getenv("PTCRYS_COMPAT_CNY_QUOTA_PER_UNIT") != ""
}

// The source site subtracts nominal CNY, without any exchange-rate conversion.
// An explicit exact power-of-ten scale must match the running native wallet
// units. This opt-in never gives a USD deployment a misleading CNY label.
func ptcrysUsageScale(active float64) (int32, bool) {
	scale := os.Getenv("PTCRYS_COMPAT_CNY_QUOTA_PER_UNIT")
	if len(scale) < 1 || len(scale) > 9 || scale[0] != '1' || strings.Trim(scale[1:], "0") != "" {
		return 0, false
	}
	value, err := strconv.ParseInt(scale, 10, 64)
	if err != nil || active != float64(value) || !common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		return 0, false
	}
	return int32(len(scale) - 1), true
}

func usageMoney(d decimal.Decimal, places int32) json.Number {
	return json.Number(d.Shift(-places).String())
}

func usageStatus(token *model.Token, now time.Time) (string, bool) {
	switch token.Status {
	case common.TokenStatusEnabled, common.TokenStatusExpired, common.TokenStatusExhausted:
	default:
		return "disabled", false
	}
	switch {
	case token.Status == common.TokenStatusExpired || (token.ExpiredTime != -1 && token.ExpiredTime <= now.Unix()):
		return "expired", true
	case token.Status == common.TokenStatusExhausted || (!token.UnlimitedQuota && token.RemainQuota <= 0):
		return "quota_exhausted", true
	case token.Status == common.TokenStatusEnabled:
		return "active", true
	default:
		return "disabled", false
	}
}

func usageWalletShape(token *model.Token, available int64, places int32, now time.Time, activePlan bool) (gin.H, error) {
	status, valid := usageStatus(token, now)
	if !valid {
		return nil, errUsageKeyNotAuthorized
	}
	r := gin.H{"isValid": true, "status": status, "unit": "CNY"}
	if token.ExpiredTime != -1 {
		unix := time.Unix(token.ExpiredTime, 0).UTC()
		r["expires_at"] = unix
		r["days_until_expiry"] = max(0, int(unix.Sub(now).Hours()/24))
	}
	if !token.UnlimitedQuota {
		// An exhausted or overspent Key displays zero remaining, but spent
		// and granted still come from that Key, not from the user wallet.
		used := decimal.NewFromInt(int64(token.UsedQuota))
		left := decimal.NewFromInt(int64(token.RemainQuota))
		grant := used.Add(left)
		if used.IsNegative() || grant.IsNegative() {
			return nil, errUsageKeyNotAuthorized
		}
		r["mode"] = "quota_limited"
		r["remaining"] = usageMoney(decimal.Max(left, decimal.Zero), places)
		r["quota"] = gin.H{"limit": usageMoney(grant, places), "used": usageMoney(used, places), "remaining": r["remaining"], "unit": "CNY"}
		return r, nil
	}
	if !token.AllowUserQuotaQuery {
		return nil, errUsageWalletNotAllowed
	}
	if activePlan {
		// Decline instead of showing a wallet number for a subscription.
		// Daily/weekly/monthly windows require a separate verified mapping.
		return nil, errUsageUnsupportedPlan
	}
	r["mode"] = "unrestricted"
	r["planName"] = "钱包余额"
	r["remaining"] = usageMoney(decimal.NewFromInt(available), places)
	r["balance"] = r["remaining"]
	return r, nil
}

func legacySubscriptionUsageShape(token *model.Token, ent *model.LegacyEntitlement, places int32, now time.Time) (gin.H, error) {
	status, valid := usageStatus(token, now)
	if !valid {
		return nil, errUsageKeyNotAuthorized
	}
	r := gin.H{"mode": "unrestricted", "isValid": true, "status": status, "unit": "CNY", "planName": token.Group}
	if ent == nil || !ent.ActiveAt(now) {
		return r, nil
	} // no wallet or guessed balance on absent plan
	ent.ProjectWindows(now, false)
	b := gin.H{"starts_at": ent.StartsAt, "expires_at": ent.ExpiresAt}
	var min *int64
	for _, w := range []struct {
		name         string
		start, reset *time.Time
		used         int64
		limit        *int64
	}{
		{"daily", ent.DailyStart, ent.DailyResetAt(), ent.DailyUsed, ent.DailyLimit},
		{"weekly", ent.WeeklyStart, ent.WeeklyResetAt(), ent.WeeklyUsed, ent.WeeklyLimit},
		{"monthly", ent.MonthlyStart, ent.MonthlyResetAt(), ent.MonthlyUsed, ent.MonthlyLimit},
	} {
		b[w.name+"_window_start"] = w.start
		b[w.name+"_reset_at"] = w.reset
		b[w.name+"_usage_usd"] = usageMoney(decimal.NewFromInt(w.used), places) // existing Sub2API field contract (nominal units)
		b[w.name+"_limit_usd"] = nil
		if w.limit != nil {
			b[w.name+"_limit_usd"] = usageMoney(decimal.NewFromInt(*w.limit), places)
			remaining := max(*w.limit-w.used, 0)
			if min == nil || remaining < *min {
				min = &remaining
			}
		}
	}
	if min != nil {
		r["remaining"] = usageMoney(decimal.NewFromInt(*min), places)
	}
	r["subscription"] = b
	return r, nil
}

func usageTimeRange(c *gin.Context, now time.Time) (location *time.Location, dayStart, lookback, until, modelStart, modelEnd time.Time, err error) {
	location, err = time.LoadLocation("Asia/Shanghai")
	if location == nil {
		return
	}
	if name := c.Query("timezone"); name != "" && len(name) <= 80 && !strings.Contains(name, "..") {
		if selected, loadErr := time.LoadLocation(name); loadErr == nil && selected.String() != "Local" {
			location = selected
		}
	}
	now = now.In(location)
	dayStart = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, location)
	days := 30
	if raw := strings.TrimSpace(c.Query("days")); raw != "" {
		days, err = strconv.Atoi(raw)
		if err != nil || days < 1 || days > 90 {
			err = errors.New("Invalid days, allowed range is 1-90")
			return
		}
	}
	lookback, until = dayStart.AddDate(0, 0, 1-days), dayStart.AddDate(0, 0, 1)
	modelStart, modelEnd = now.AddDate(0, 0, -30), now
	if t, parseErr := time.ParseInLocation("2006-01-02", c.Query("start_date"), location); parseErr == nil {
		modelStart = t
	}
	if t, parseErr := time.ParseInLocation("2006-01-02", c.Query("end_date"), location); parseErr == nil {
		modelEnd = t.AddDate(0, 0, 1)
	}
	if modelStart.After(modelEnd) || modelEnd.After(until) || modelStart.Before(until.AddDate(0, 0, -366)) {
		err = errors.New("Invalid model usage date range")
	}
	return
}

type perKeyConsumption struct {
	Day              string `gorm:"column:bucket_day"`
	Model            string `gorm:"column:model_name"`
	Requests         int64
	InputTokens      int64
	OutputTokens     int64
	TotalTokens      int64
	RecordedQuotaStr string `gorm:"column:recorded_quota"`
}

func (m perKeyConsumption) shape(places int32) (gin.H, error) {
	d, err := decimal.NewFromString(m.RecordedQuotaStr)
	if err != nil {
		return nil, err
	}
	r := gin.H{"requests": m.Requests, "input_tokens": m.InputTokens, "output_tokens": m.OutputTokens, "total_tokens": m.TotalTokens,
		"actual_cost": usageMoney(d, places)}
	if m.Day != "" {
		r["date"] = m.Day
	}
	if m.Model != "" {
		r["model"] = m.Model
	}
	return r, nil
}

// Only published, same-Key recorded consumption is shown. The old ledger is
// available separately. Do not invent pre-discount cost or missing token data.
func addPtcrysUsageStats(c *gin.Context, r gin.H, uid, tid int, places int32, loc *time.Location, dayStart, lookback, until, modelStart, modelEnd time.Time) {
	if model.LOG_DB == nil || common.LogDatabaseType() != common.DatabaseTypePostgreSQL {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 1500*time.Millisecond)
	defer cancel()
	base := func() *gorm.DB {
		return model.LOG_DB.WithContext(ctx).Model(&model.Log{}).Where("user_id = ? AND token_id = ? AND type = ?", uid, tid, model.LogTypeConsume)
	}
	const fields = `COUNT(*) AS requests, COALESCE(SUM(prompt_tokens),0) AS input_tokens,
		COALESCE(SUM(completion_tokens),0) AS output_tokens, COALESCE(SUM(prompt_tokens::bigint + completion_tokens),0) AS total_tokens,
		COALESCE(SUM(quota),0)::text AS recorded_quota`
	var total, today perKeyConsumption
	if base().Select(fields).Scan(&total).Error == nil && base().Where("created_at >= ? AND created_at < ?", dayStart.Unix(), until.Unix()).Select(fields).Scan(&today).Error == nil {
		tot, err1 := total.shape(places)
		td, err2 := today.shape(places)
		if err1 == nil && err2 == nil {
			r["usage"] = gin.H{"today": td, "total": tot, "scope": "new_api_recorded_consumption"}
		}
	}
	asRows := func(rows []perKeyConsumption) ([]gin.H, bool) {
		v := make([]gin.H, 0, len(rows))
		for _, metric := range rows {
			m, err := metric.shape(places)
			if err != nil {
				return nil, false
			}
			v = append(v, m)
		}
		return v, true
	}
	var daily, perModel []perKeyConsumption
	if base().Where("created_at >= ? AND created_at < ?", lookback.Unix(), until.Unix()).
		Select(`to_char(timezone(?,to_timestamp(created_at)), 'YYYY-MM-DD') AS bucket_day, `+fields, loc.String()).
		Group("bucket_day").Order("bucket_day").Scan(&daily).Error == nil {
		if d, ok := asRows(daily); ok {
			r["daily_usage"] = d
		}
	}
	if base().Where("created_at >= ? AND created_at < ?", modelStart.Unix(), modelEnd.Unix()).
		Select("model_name, "+fields).Group("model_name").Order("requests DESC, model_name ASC").Limit(100).Scan(&perModel).Error == nil {
		if m, ok := asRows(perModel); ok {
			r["model_stats"] = m
		}
	}
}

func PtcrysLegacyUsage(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !ptcrysLegacyUsageConfigured() {
		c.Status(http.StatusNotFound)
		return
	}
	common.OptionMapRWMutex.RLock()
	places, ok := ptcrysUsageScale(common.QuotaPerUnit)
	common.OptionMapRWMutex.RUnlock()
	if !ok || model.DB == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": gin.H{"message": "Current wallet units are not verified"}})
		return
	}
	uid, tid := c.GetInt("id"), c.GetInt("token_id")
	key := c.GetString("token_key")
	if uid <= 0 || tid <= 0 || key == "" {
		c.Status(http.StatusUnauthorized)
		return
	}
	now := time.Now()
	loc, dayStart, lookback, until, modelStart, modelEnd, err := usageTimeRange(c, now)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{"message": err.Error()}})
		return
	}
	// In transfer mode, reads also verify the current account owner. A stale
	// request cannot display its previously selected origin's wallet.
	release, err := service.AdmitRelayForTransfer(c, uid)
	if errors.Is(err, service.ErrLegacyQQVerificationRequired) {
		c.JSON(http.StatusForbidden, gin.H{"error": gin.H{"message": "请先在旧站完成 QQ 群认证后再查询用量。"}})
		return
	}
	if err != nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	defer release()
	var r gin.H
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
	defer cancel()
	err = model.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var token model.Token
		if err := tx.Where("id = ? AND user_id = ?", tid, uid).First(&token).Error; err != nil {
			return err
		}
		// Re-check fresh permissions; TokenAuthReadOnly may have used Redis.
		if token.Key != key {
			return errUsageKeyNotAuthorized
		}
		if ips := token.GetIpLimits(); len(ips) > 0 {
			ip := net.ParseIP(c.ClientIP())
			if ip == nil || !common.IsIpInCIDRList(ip, ips) {
				return errUsageKeyNotAuthorized
			}
		}
		var user model.User
		if err := tx.Select("id", "status", "quota").Where("id = ?", uid).First(&user).Error; err != nil {
			return err
		}
		if user.Status != common.UserStatusEnabled {
			return errUsageKeyNotAuthorized
		}
		if token.UnlimitedQuota && model.IsLegacySubscriptionGroup(token.Group) {
			if !model.LegacySubscriptionWindowsEnabled() {
				return errUsageUnsupportedPlan
			}
			ent, e := model.LegacyEntitlementByGroup(tx, uid, token.Group)
			if e != nil && !errors.Is(e, gorm.ErrRecordNotFound) {
				return e
			}
			r, err = legacySubscriptionUsageShape(&token, ent, places, now)
			return err
		}
		var subscriptions int64
		if token.UnlimitedQuota && token.AllowUserQuotaQuery {
			if err := tx.Model(&model.UserSubscription{}).Where("user_id = ? AND status = ? AND start_time <= ? AND end_time > ?", uid, "active", now.Unix(), now.Unix()).Count(&subscriptions).Error; err != nil {
				return err
			}
		}
		r, err = usageWalletShape(&token, int64(user.Quota), places, now, subscriptions > 0)
		return err
	}, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		switch {
		case errors.Is(err, errUsageKeyNotAuthorized), errors.Is(err, errUsageWalletNotAllowed), errors.Is(err, gorm.ErrRecordNotFound):
			c.JSON(http.StatusForbidden, gin.H{"error": gin.H{"message": "Usage is not available for this key"}})
		case errors.Is(err, errUsageUnsupportedPlan):
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": gin.H{"message": "Subscription usage is not available through this compatibility endpoint"}})
		default:
			c.Status(http.StatusServiceUnavailable)
		}
		return
	}
	addPtcrysUsageStats(c, r, uid, tid, places, loc, dayStart, lookback, until, modelStart, modelEnd)
	c.JSON(http.StatusOK, r)
}
