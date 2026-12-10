package service

import (
	"testing"

	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPtcrysNativeClaudeCacheTariffUsesProviderSemantics(t *testing.T) {
	const expression = `tier("claude",p*9+c*45+cr*.225+cc*11.25+cc1h*18)`
	usage := &dto.Usage{
		UsageSemantic: "anthropic", PromptTokens: 10, CompletionTokens: 2,
		PromptTokensDetails:         dto.InputTokenDetails{CachedTokens: 15, CachedCreationTokens: 10},
		ClaudeCacheCreation5mTokens: 3,
		ClaudeCacheCreation1hTokens: 7,
	}
	params := BuildTieredTokenParams(usage, true, billingexpr.UsedVars(expression))
	assert.Equal(t, float64(35), params.Len)
	assert.Equal(t, float64(10), params.P) // Native input excludes cache reads and writes.
	assert.Equal(t, float64(15), params.CR)
	assert.Equal(t, float64(3), params.CC)
	assert.Equal(t, float64(7), params.CC1h)
	cost, trace, err := billingexpr.RunExpr(expression, params)
	require.NoError(t, err)
	assert.Equal(t, "claude", trace.MatchedTier)
	assert.InDelta(t, 343.125, cost, 0.0000001)
}
