package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const groupRatioFollowScale = 8
const trustedGroupIdentityHeader = "X-Sub2API-Billing-Group-Identity"
const trustedGroupIdentity = "direct-key-v1"

var ratioDecimalPattern = regexp.MustCompile(`^([0-9]{1,5})(\.[0-9]{1,16})?$`)
var maxFollowRatio = decimal.NewFromInt(10000)
var groupRatioFollowMu sync.Mutex // serialize persistence + local publication; never held over I/O to upstream
var groupRatioWorkerOnce sync.Once
var ErrStaleGroupRatioFollow = errors.New("Group ratio changed; reload and retry")

type GroupRatioFollowInput struct {
	Mode            string `json:"mode"`
	Value           string `json:"value"`
	Connection      string `json:"connection"`
	UpstreamGroup   string `json:"upstream_group"`
	IntervalSeconds int    `json:"interval_seconds"`
	Paused          bool   `json:"paused"`
	Revision        int64  `json:"revision"`
}

type groupRatioConnection struct {
	BaseURL string `json:"base_url"`
	Token   string `json:"token"`
	// A dedicated key must be directly bound. Pin both the immutable group ID
	// and its expected label; a response without proof never reprices this site.
	Group   string `json:"group"`
	GroupID int64  `json:"group_id"`
}

type GroupRatioConnectionChoice struct {
	Name  string `json:"name"`
	Group string `json:"group"`
}

func parseFollowRatio(s string) (decimal.Decimal, error) {
	if ratioDecimalPattern.MatchString(s) {
		v, err := decimal.NewFromString(s)
		if err == nil && v.LessThanOrEqual(maxFollowRatio) {
			return v, nil
		}
	}
	return decimal.Zero, errors.New("Invalid group ratio")
}

func calculateGroupRatio(mode, value, upstream string) (string, error) {
	margin, err := parseFollowRatio(value)
	if err != nil {
		return "", err
	}
	result := margin
	switch mode {
	case "fixed":
	case "percent", "increment":
		base, err := parseFollowRatio(upstream)
		if err != nil || !base.IsPositive() {
			return "", errors.New("Upstream group ratio must be positive")
		}
		if mode == "percent" {
			result = base.Mul(decimal.NewFromInt(1).Add(margin.Shift(-2)))
		} else {
			result = base.Add(margin)
		}
	default:
		return "", errors.New("Invalid group ratio mode")
	}
	if result.GreaterThan(maxFollowRatio) {
		return "", errors.New("Invalid group ratio")
	}
	rounded := result.Round(groupRatioFollowScale)
	if result.IsPositive() && rounded.IsZero() {
		return "", errors.New("Group ratio below supported precision")
	}
	return rounded.String(), nil
}

func readGroupRatioConnections() (map[string]groupRatioConnection, error) {
	connections := map[string]groupRatioConnection{}
	path := os.Getenv("PTCRYS_GROUP_RATIO_CONNECTIONS_FILE")
	if path == "" {
		return connections, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("Upstream connection configuration unavailable")
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > 65536 || st.Mode().Perm()&0077 != 0 {
		return nil, errors.New("Upstream connection configuration unavailable")
	}
	body, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil || len(body) > 65536 || json.Unmarshal(body, &connections) != nil {
		return nil, errors.New("Invalid upstream connection configuration")
	}
	for alias, c := range connections {
		u, e := url.Parse(c.BaseURL)
		if alias == "" || c.Group == "" || strings.TrimSpace(c.Group) != c.Group || len(c.Group) > 200 || c.GroupID <= 0 || strings.TrimSpace(c.Token) != c.Token || c.Token == "" || strings.ContainsAny(c.Token, "\r\n") || e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || u.RawPath != "" || (strings.TrimSuffix(u.Path, "/") != "" && strings.TrimSuffix(u.Path, "/") != "/v1") {
			return nil, errors.New("Invalid upstream connection configuration")
		}
	}
	return connections, nil
}

func GroupRatioConnections() ([]GroupRatioConnectionChoice, error) {
	connections, err := readGroupRatioConnections()
	if err != nil {
		return nil, err
	}
	result := make([]GroupRatioConnectionChoice, 0, len(connections))
	for k, v := range connections {
		result = append(result, GroupRatioConnectionChoice{Name: k, Group: v.Group})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result, nil
}

func decodeSub2Ratio(body []byte, group string, groupID int64, now time.Time) (string, error) {
	var r struct {
		Object        string      `json:"object"`
		Version       int         `json:"schema_version"`
		Scope         string      `json:"billing_scope"`
		Group         string      `json:"group_name"`
		GroupID       int64       `json:"group_id"`
		GroupIdentity string      `json:"group_identity"`
		Ratio         json.Number `json:"group_rate_multiplier"`
		ObservedAt    time.Time   `json:"observed_at"`
	}
	if json.Unmarshal(body, &r) != nil || r.Version != 1 || r.Scope != "token" || r.Object != "sub2api.key_billing" || r.ObservedAt.IsZero() {
		return "", errors.New("Unexpected upstream billing response")
	}
	if r.GroupIdentity != trustedGroupIdentity || r.GroupID != groupID || groupID <= 0 || r.Group != group || group == "" {
		return "", errors.New("Upstream group does not match connection")
	}
	if r.ObservedAt.Before(now.Add(-90*time.Second)) || r.ObservedAt.After(now.Add(30*time.Second)) {
		return "", errors.New("Unexpected upstream billing response")
	}
	// Use the declared group base only, never the token's personal/peak rate.
	v, err := parseFollowRatio(r.Ratio.String())
	if err != nil || !v.IsPositive() {
		return "", errors.New("Upstream group ratio must be positive")
	}
	return v.String(), nil
}

func readUpstreamGroupRatio(ctx context.Context, alias, group string) (string, error) {
	connections, err := readGroupRatioConnections()
	if err != nil {
		return "", err
	}
	c, ok := connections[alias]
	if !ok || c.Group != group {
		return "", errors.New("Upstream group does not match connection")
	}
	endpoint := strings.TrimSuffix(strings.TrimSuffix(c.BaseURL, "/"), "/v1") + "/v1/sub2api/billing"
	if ssrfProtectedHTTPClient == nil || !groupRatioFetchProtectionEnabled() || ValidateSSRFProtectedFetchURL(endpoint) != nil {
		return "", errors.New("Upstream URL blocked by fetch policy")
	}
	cl := *ssrfProtectedHTTPClient
	cl.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", errors.New("Invalid upstream connection configuration")
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set(trustedGroupIdentityHeader, trustedGroupIdentity)
	resp, err := cl.Do(req)
	if err != nil {
		return "", errors.New("Upstream request failed or timed out")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case 200:
	case 401, 403, 409:
		return "", errors.New("Upstream authentication failed or group unavailable")
	default:
		return "", errors.New("Upstream returned an unsuccessful response")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if err != nil || len(body) > 65536 {
		return "", errors.New("Unexpected upstream billing response")
	}
	return decodeSub2Ratio(body, group, c.GroupID, time.Now())
}

func PreviewGroupRatioFollow(ctx context.Context, input GroupRatioFollowInput) (upstream, computed string, err error) {
	if _, err = parseFollowRatio(input.Value); err != nil {
		return
	}
	switch input.Mode {
	case "fixed":
	case "percent", "increment":
		if input.IntervalSeconds < 30 || input.IntervalSeconds > 86400 {
			err = errors.New("Sync interval must be between 30 and 86400 seconds")
			return
		}
		upstream, err = readUpstreamGroupRatio(ctx, input.Connection, input.UpstreamGroup)
		if err != nil {
			return
		}
	default:
		err = errors.New("Invalid group ratio mode")
		return
	}
	computed, err = calculateGroupRatio(input.Mode, input.Value, upstream)
	return
}

func ListGroupRatioFollow(ctx context.Context) ([]model.GroupRatioFollow, error) {
	rows := []model.GroupRatioFollow{}
	err := model.DB.WithContext(ctx).Order("group_name").Find(&rows).Error
	return rows, err
}

func publishGroupRatioFollow(r model.GroupRatioFollow) error {
	ratio, err := parseFollowRatio(r.Effective)
	if err != nil {
		return err
	}
	if ratio_setting.SetManagedGroupRatio(r.GroupName, ratio.InexactFloat64()) {
		model.InvalidatePricingCache()
	}
	return nil
}

func InitializeGroupRatioFollow(ctx context.Context) error {
	rows, err := ListGroupRatioFollow(ctx)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if err := publishGroupRatioFollow(r); err != nil {
			return err
		}
	}
	return nil
}

func SaveGroupRatioFollow(ctx context.Context, group string, input GroupRatioFollowInput) (model.GroupRatioFollow, error) {
	var row model.GroupRatioFollow
	if !ratio_setting.ContainsGroupRatio(group) || group == "auto" {
		return row, errors.New("Local group does not exist")
	}
	var upstream, computed string
	var err error
	var beforeAttempt int64
	// Pausing is offline: preserve the currently effective rate even when the
	// upstream is down. Other edits must pass a fresh read before activation.
	if !(input.Paused && input.Mode != "fixed") {
		if input.Mode != "fixed" && input.Revision != 0 {
			var existing model.GroupRatioFollow
			if err = model.DB.WithContext(ctx).First(&existing, "group_name = ?", group).Error; err != nil {
				return row, err
			}
			if existing.Revision != input.Revision {
				return row, ErrStaleGroupRatioFollow
			}
			beforeAttempt = existing.Attempt
		}
		upstream, computed, err = PreviewGroupRatioFollow(ctx, input)
		if err != nil {
			return row, err
		}
	}
	groupRatioFollowMu.Lock()
	defer groupRatioFollowMu.Unlock()
	err = model.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		query := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&row, "group_name = ?", group)
		newRow := errors.Is(query.Error, gorm.ErrRecordNotFound)
		if query.Error != nil && !newRow {
			return query.Error
		}
		if row.Revision != input.Revision || !ratio_setting.ContainsGroupRatio(group) ||
			(input.Mode != "fixed" && !input.Paused && row.Attempt != beforeAttempt) {
			return ErrStaleGroupRatioFollow
		}
		if input.Paused && input.Mode != "fixed" {
			if newRow || row.Mode != input.Mode || row.Value != input.Value || row.Connection != input.Connection || row.UpstreamGroup != input.UpstreamGroup || row.IntervalSeconds != input.IntervalSeconds {
				return errors.New("Pause requires an unchanged saved follow rule")
			}
			row.Paused = true
		} else {
			row = model.GroupRatioFollow{GroupName: group, Mode: input.Mode, Value: input.Value, Effective: computed, Revision: row.Revision}
			if input.Mode != "fixed" {
				now := time.Now().Unix()
				row.Connection = input.Connection
				row.UpstreamGroup = input.UpstreamGroup
				row.IntervalSeconds = input.IntervalSeconds
				row.LastUpstream = upstream
				row.LastComputed = computed
				row.LastSuccess = now
				row.LastAttempt = now
			}
		}
		row.Revision++
		if newRow {
			return tx.Create(&row).Error
		}
		q := tx.Model(&model.GroupRatioFollow{}).Where("group_name = ? AND revision = ?", group, input.Revision).Select("*").Updates(&row)
		if q.Error != nil {
			return q.Error
		}
		if q.RowsAffected != 1 {
			return ErrStaleGroupRatioFollow
		}
		return nil
	})
	if err == nil {
		err = publishGroupRatioFollow(row)
	}
	return row, err
}

func SyncGroupRatioFollow(ctx context.Context, group string, scheduled bool) (row model.GroupRatioFollow, err error) {
	return syncGroupRatioFollow(ctx, group, scheduled, readUpstreamGroupRatio)
}

func syncGroupRatioFollow(ctx context.Context, group string, scheduled bool, read func(context.Context, string, string) (string, error)) (row model.GroupRatioFollow, err error) {
	now := time.Now().Unix()
	err = model.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if e := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&row, "group_name = ?", group).Error; e != nil {
			return e
		}
		if row.Mode == "fixed" || row.Paused || !ratio_setting.ContainsGroupRatio(group) || (scheduled && now < row.LastAttempt+int64(row.IntervalSeconds)) {
			return ErrStaleGroupRatioFollow
		}
		q := tx.Model(&model.GroupRatioFollow{}).Where("group_name = ? AND revision = ? AND attempt = ?", group, row.Revision, row.Attempt).Updates(map[string]any{"attempt": row.Attempt + 1, "last_attempt": now})
		if q.Error != nil {
			return q.Error
		}
		if q.RowsAffected != 1 {
			return ErrStaleGroupRatioFollow
		}
		row.Attempt++
		row.LastAttempt = now
		return nil
	})
	if err != nil {
		return
	}
	upstream, failure := read(ctx, row.Connection, row.UpstreamGroup)
	var computed string
	if failure == nil {
		computed, failure = calculateGroupRatio(row.Mode, row.Value, upstream)
	}
	// Persist the outcome even if the browser disconnected after starting the job.
	applyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	groupRatioFollowMu.Lock()
	defer groupRatioFollowMu.Unlock()
	updates := map[string]any{"last_error": ""}
	if failure != nil {
		updates["last_error"] = failure.Error()
	} else {
		updates["last_success"] = time.Now().Unix()
		updates["last_upstream"] = upstream
		updates["last_computed"] = computed
		updates["effective"] = computed
	}
	q := model.DB.WithContext(applyCtx).Model(&model.GroupRatioFollow{}).Where("group_name = ? AND revision = ? AND attempt = ?", group, row.Revision, row.Attempt).Updates(updates)
	if q.Error != nil {
		return row, q.Error
	}
	if q.RowsAffected != 1 {
		return row, ErrStaleGroupRatioFollow
	}
	if failure != nil {
		row.LastError = failure.Error()
	} else {
		row.LastError = ""
		row.LastSuccess = updates["last_success"].(int64)
		row.LastUpstream = upstream
		row.LastComputed = computed
		row.Effective = computed
		err = publishGroupRatioFollow(row)
	}
	return
}

func StartGroupRatioFollow() {
	if !common.IsMasterNode {
		return
	}
	groupRatioWorkerOnce.Do(func() {
		go func() {
			t := time.NewTicker(5 * time.Second)
			defer t.Stop()
			for range t.C {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				rows, err := ListGroupRatioFollow(ctx)
				cancel()
				if err != nil {
					common.SysError(common.LogText("Could not load group ratio sync rules"))
					continue
				}
				now := time.Now().Unix()
				for _, r := range rows {
					if r.Mode == "fixed" || r.Paused || now < r.LastAttempt+int64(r.IntervalSeconds) {
						continue
					}
					ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
					_, err := SyncGroupRatioFollow(ctx, r.GroupName, true)
					cancel()
					if err != nil && !errors.Is(err, ErrStaleGroupRatioFollow) {
						common.SysError(common.LogText("Group ratio sync state update failed"))
					}
				}
			}
		}()
	})
}
