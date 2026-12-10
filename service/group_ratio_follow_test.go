package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestGroupRatioFollowTwoIndependentRules(t *testing.T) {
	const pct, add = "pt-crys-follow-pct", "pt-crys-follow-add"
	ctx := context.Background()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	previous, groups := model.DB, ratio_setting.GroupRatio2JSONString()
	t.Cleanup(func() {
		model.DB = previous
		require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(groups))
		require.NoError(t, sqlDB.Close())
	})
	model.DB = db
	require.NoError(t, db.AutoMigrate(&model.GroupRatioFollow{}))
	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"pt-crys-follow-pct":0.50,"pt-crys-follow-add":0.60}`))
	require.NoError(t, db.Create([]model.GroupRatioFollow{
		{GroupName: pct, Mode: "percent", Value: "20", Effective: "0.5", Revision: 1, IntervalSeconds: 300},
		{GroupName: add, Mode: "increment", Value: "0.02", Effective: "0.6", Revision: 1, IntervalSeconds: 300},
	}).Error)
	require.NoError(t, InitializeGroupRatioFollow(ctx))
	read := func(v string) func(context.Context, string, string) (string, error) {
		return func(context.Context, string, string) (string, error) { return v, nil }
	}
	for _, c := range []struct {
		upstream, percent, increment string
		pctRate, addRate             float64
	}{
		{"0.10", "0.12", "0.12", 0.12, 0.12},
		{"0.20", "0.24", "0.22", 0.24, 0.22},
		{"0.20", "0.24", "0.22", 0.24, 0.22},
		{"0.08", "0.096", "0.1", 0.096, 0.1},
	} {
		initialOther := ratio_setting.GetGroupRatio(add)
		row, err := syncGroupRatioFollow(ctx, pct, false, read(c.upstream))
		require.NoError(t, err)
		assert.Equal(t, c.percent, row.Effective)
		assert.Equal(t, c.pctRate, ratio_setting.GetGroupRatio(pct))
		assert.Equal(t, initialOther, ratio_setting.GetGroupRatio(add))
		row, err = syncGroupRatioFollow(ctx, add, false, read(c.upstream))
		require.NoError(t, err)
		assert.Equal(t, c.increment, row.Effective)
		assert.Equal(t, c.addRate, ratio_setting.GetGroupRatio(add))
		assert.Equal(t, "", row.LastError)
	}
	row, err := syncGroupRatioFollow(ctx, add, false, func(context.Context, string, string) (string, error) {
		return "", errors.New("Upstream request failed or timed out")
	})
	require.NoError(t, err)
	assert.Equal(t, "Upstream request failed or timed out", row.LastError)
	assert.Equal(t, 0.1, ratio_setting.GetGroupRatio(add))
	row, err = syncGroupRatioFollow(ctx, add, false, read("0.20"))
	require.NoError(t, err)
	assert.Equal(t, "", row.LastError)
	assert.Equal(t, 0.22, ratio_setting.GetGroupRatio(add))

	// Pull an older response back after a newer response already committed.
	_, err = syncGroupRatioFollow(ctx, pct, false, func(context.Context, string, string) (string, error) {
		_, err := syncGroupRatioFollow(ctx, pct, false, read("0.2"))
		require.NoError(t, err)
		return "0.08", nil
	})
	require.ErrorIs(t, err, ErrStaleGroupRatioFollow)
	assert.Equal(t, 0.24, ratio_setting.GetGroupRatio(pct))
	paused, err := SaveGroupRatioFollow(ctx, pct, GroupRatioFollowInput{Mode: "percent", Value: "20", IntervalSeconds: 300, Paused: true, Revision: 1})
	require.NoError(t, err)
	assert.True(t, paused.Paused)
	assert.Equal(t, 0.24, ratio_setting.GetGroupRatio(pct))
	_, err = syncGroupRatioFollow(ctx, pct, false, read("0.08"))
	require.ErrorIs(t, err, ErrStaleGroupRatioFollow)
	_, err = SaveGroupRatioFollow(ctx, pct, GroupRatioFollowInput{Mode: "fixed", Value: "0.75", Revision: paused.Revision})
	require.NoError(t, err)
	assert.Equal(t, 0.75, ratio_setting.GetGroupRatio(pct))
	assert.Equal(t, 0.22, ratio_setting.GetGroupRatio(add))
}

func TestGroupRatioFollowUpstreamContract(t *testing.T) {
	payload := `{"object":"sub2api.key_billing","schema_version":1,"billing_scope":"token","group_name":"vendor-A","group_id":19,"group_identity":"direct-key-v1","group_rate_multiplier":0.1000,"user_rate_multiplier":0.03,"effective_rate_multiplier":0.3,"observed_at":"2026-12-10T01:00:00+08:00"}`
	now := time.Date(2026, 12, 9, 17, 0, 24, 0, time.UTC)
	upstream, err := decodeSub2Ratio([]byte(payload), "vendor-A", 19, now)
	require.NoError(t, err)
	assert.Equal(t, "0.1", upstream)
	_, err = decodeSub2Ratio([]byte(payload), "vendor-B", 19, now)
	require.Error(t, err)
	_, err = decodeSub2Ratio([]byte(payload), "vendor-A", 20, now)
	require.Error(t, err)
	_, err = decodeSub2Ratio([]byte(strings.ReplaceAll(payload, `"group_identity":"direct-key-v1",`, "")), "vendor-A", 19, now)
	require.Error(t, err)
	_, err = decodeSub2Ratio([]byte(payload), "vendor-A", 19, now.Add(2*time.Minute))
	require.Error(t, err)
	_, err = calculateGroupRatio("increment", "0.02", "0")
	require.Error(t, err)
	computed, err := calculateGroupRatio("percent", "20", "0.0000000125")
	require.NoError(t, err)
	assert.Equal(t, "0.00000002", computed)
}
