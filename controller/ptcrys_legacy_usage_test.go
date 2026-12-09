package controller

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPtcrysLegacyUsageWalletScopeAndNominalPrecision(t *testing.T) {
	now := time.Unix(1796860800, 0)
	const wallet = 1212345678
	limits := &model.Token{Status: common.TokenStatusEnabled, ExpiredTime: -1, UsedQuota: 12345678, RemainQuota: 39999999, AllowUserQuotaQuery: true}
	row, err := usageWalletShape(limits, wallet, 8, now, true)
	require.NoError(t, err)
	assert.Equal(t, "quota_limited", row["mode"])
	assert.Equal(t, json.Number("0.39999999"), row["remaining"])
	assert.Equal(t, gin.H{"limit": json.Number("0.52345677"), "used": json.Number("0.12345678"), "remaining": json.Number("0.39999999"), "unit": "CNY"}, row["quota"])
	assert.NotContains(t, row, "balance")
	limits.RemainQuota = -1
	row, err = usageWalletShape(limits, wallet, 8, now, false)
	require.NoError(t, err)
	assert.Equal(t, json.Number("0"), row["remaining"])
	assert.Equal(t, "quota_exhausted", row["status"])
	limits.ExpiredTime = now.Add(-time.Second).Unix()
	row, err = usageWalletShape(limits, wallet, 8, now, false)
	require.NoError(t, err)
	assert.Equal(t, "expired", row["status"])
	assert.True(t, row["isValid"].(bool))
	unlimited := &model.Token{Status: common.TokenStatusEnabled, UnlimitedQuota: true, ExpiredTime: -1}
	_, err = usageWalletShape(unlimited, wallet, 8, now, false)
	require.ErrorIs(t, err, errUsageWalletNotAllowed)
	unlimited.AllowUserQuotaQuery = true
	_, err = usageWalletShape(unlimited, wallet, 8, now, true)
	require.ErrorIs(t, err, errUsageUnsupportedPlan)
	row, err = usageWalletShape(unlimited, wallet, 8, now, false)
	require.NoError(t, err)
	assert.Equal(t, json.Number("12.12345678"), row["balance"])
	assert.Equal(t, "CNY", row["unit"])
	unlimited.Status = 0
	unlimited.ExpiredTime = now.Unix() - 1
	_, err = usageWalletShape(unlimited, wallet, 8, now, false)
	require.ErrorIs(t, err, errUsageKeyNotAuthorized)
}
