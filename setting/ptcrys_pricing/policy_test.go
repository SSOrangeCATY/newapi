package ptcrys_pricing

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPtcrysNominalScopedScheduleAndCache(t *testing.T) {
	flat := `(len > 90000 ? tier("long", p*10+c*20+cr*1+cc*3+cc12h*6) : tier("base", p*5+c*10+cr*0.5+cc*1.5+cc12h*3))`
	alternative := `tier("other", p*2+c*4+cr*1+cc*3+cc12h*6)`
	raw, err := json.Marshal(Manifest{Schema: 1, Purpose: "replay_only", Currency: "CNY", Scale: 100_000_000, SourceSHA256: strings.Repeat("1", 64), Groups: map[string]map[string]Rule{
		"ptretail-1": {"fixture": {Expr: flat, Timezone: "Asia/Shanghai", WeekdaysOnly: true, Periods: []Period{{Start: 9 * 3600, End: 10 * 3600, Expr: flat + " * 2"}}}},
		"ptretail-2": {"fixture": {Expr: alternative}},
	}})
	require.NoError(t, err)
	m, err := Parse(raw)
	require.NoError(t, err)
	q := billingexpr.TokenParams{P: 10, C: 2, CR: 100, CC: 3, CC12h: 7, Len: 100_000}
	in := time.Date(2026, 12, 9, 1, 30, 0, 0, time.UTC) // Wed 09:30 local.
	off := in.Add(30 * time.Minute)
	for _, v := range []struct {
		g    string
		at   time.Time
		cost float64
		tier string
	}{
		{"ptretail-1", in, 582, "long"}, {"ptretail-1", off, 291, "long"}, {"ptretail-1", in.Add(72 * time.Hour), 291, "long"}, {"ptretail-2", in, 179, "other"},
	} {
		e, ok := m.Expression(v.g, "fixture", v.at, 100_000_000)
		require.True(t, ok)
		result, trace, err := billingexpr.RunExpr(e, q)
		require.NoError(t, err)
		assert.Equal(t, v.cost, result)
		assert.Equal(t, v.tier, trace.MatchedTier)
	}
	_, ok := m.Expression("ptretail-1", "Fixture", in, 100_000_000)
	assert.False(t, ok)
	_, ok = m.Expression("ptretail-1", "fixture", in, 500_000)
	assert.False(t, ok)
	_, ok = m.Expression("unrelated", "fixture", in, 100_000_000)
	assert.False(t, ok)
}

func TestPtcrysProtocolKeepsNativeClaudeCacheDistinct(t *testing.T) {
	const native = `tier("claude",p*9+c*45+cr*.225+cc*11.25+cc1h*18)`
	now := time.Now()
	mk := func(protocol, expr string) (*Manifest, error) {
		raw, err := json.Marshal(Manifest{Schema: 1, Purpose: "runtime", Currency: "CNY", Scale: 100_000_000,
			SourceSHA256: strings.Repeat("a", 64), Groups: map[string]map[string]Rule{"ptretail-4": {"fixture": {Protocol: protocol, Expr: expr}}}})
		require.NoError(t, err)
		return Parse(raw)
	}
	m, err := mk(ProtocolAnthropicMessages, native)
	require.NoError(t, err)
	good, managed, err := lookup(m, "ptretail-4", "fixture", now, 100_000_000, ProtocolAnthropicMessages)
	require.NoError(t, err)
	require.True(t, managed)
	require.Equal(t, native, good)
	_, managed, err = lookup(m, "ptretail-4", "fixture", now, 100_000_000, ProtocolOpenAIText)
	assert.True(t, managed)
	assert.ErrorIs(t, err, ErrUnavailable)
	_, managed, err = lookup(m, "ptretail-4", "fixture", now, 100_000_000, "")
	assert.True(t, managed)
	assert.NoError(t, err) // Model discovery is protocol-neutral.
	for _, tc := range []struct{ protocol, expr string }{
		{"", native},
		{"future_provider", native},
		{ProtocolAnthropicMessages, `tier("missing_1h",p+c+cr+cc)`},
		{ProtocolAnthropicMessages, native + `+cc12h`},
	} {
		_, err := mk(tc.protocol, tc.expr)
		assert.ErrorIs(t, err, ErrUnavailable)
	}
	legacy, err := mk("", `tier("existing",p+c+cc12h)`)
	require.NoError(t, err)
	assert.Equal(t, ProtocolOpenAIText, legacy.Groups["ptretail-4"]["fixture"].Protocol)
}

func TestPtcrysScopedEndpointAdmission(t *testing.T) {
	m := &Manifest{Groups: map[string]map[string]Rule{
		"ptretail-1": {"fable": {Protocol: ProtocolAnthropicMessages}},
		"ptretail-2": {"chat": {Protocol: ProtocolOpenAIText}},
		"ptsub-3":    {"fable": {Protocol: ProtocolAnthropicMessages}, "chat": {Protocol: ProtocolOpenAIText}},
	}}
	for _, tc := range []struct {
		group, method, path string
		allowed             bool
	}{
		{"ptretail-1", "POST", "/v1/messages", true},
		{"ptretail-1", "POST", "/v1/responses", false},
		{"ptretail-1", "POST", "/v1/messages/count_tokens", false},
		{"ptretail-1", "GET", "/v1/messages", false},
		{"ptretail-2", "POST", "/v1/chat/completions", true},
		{"ptretail-2", "POST", "/v1/responses", true},
		{"ptretail-2", "POST", "/v1/messages", false},
		{"ptsub-3", "POST", "/v1/responses", true},
		{"ptsub-3", "POST", "/v1/messages", true},
		{"ptsub-3", "POST", "/v1/images/generations", false},
		{"ptsub-3", "POST", "/v1beta/models/chat:generateContent", false},
		{"ptsub-3", "GET", "/v1/models", true},
		{"ptretail-99", "POST", "/v1/messages", false},
		{"normal", "POST", "/v1/messages", false},
		{"auto", "POST", "/v1/messages", false},
	} {
		assert.Equal(t, tc.allowed, allowEndpoint(m, tc.group, tc.method, tc.path), "%s %s %s", tc.group, tc.method, tc.path)
	}
	assert.False(t, allowEndpoint(nil, "ptretail-1", "POST", "/v1/messages"))
}
