package helper

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPtcrysScopedClaudeWire(t *testing.T) {
	const body = `"model":"fixture","max_tokens":32,"system":[{"type":"text","text":"system","cache_control":{"type":"ephemeral","ttl":"1h"}}],"messages":[{"role":"user","content":[{"type":"text","text":"reply","cache_control":{"type":"ephemeral","ttl":"5m"}}]}]`
	for _, tc := range []struct {
		name string
		body string
		want bool
	}{
		{"two_cache_durations", `{` + body + `}`, true},
		{"standard_and_no_tools", `{` + body + `,"service_tier":"standard_only","tools":[]}`, true},
		{"fast", `{` + body + `,"speed":"fast"}`, false},
		{"unverified_service_level", `{` + body + `,"service_tier":"auto"}`, false},
		{"injected_extension", `{` + body + `,"provider_thing":{"unpriced":true}}`, false},
		{"managed_search", `{` + body + `,"tools":[{"type":"web_search_20250305","name":"web_search"}]}`, false},
		{"invalid_cache_expiry", `{"model":"fixture","max_tokens":32,"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral","ttl":"24h"}}]}]}`, false},
		{"invalid_cache_type", `{` + body + `,"cache_control":{"type":{"nested":true}}}`, false},
		{"image", `{"model":"fixture","max_tokens":32,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"https://example.invalid"}}]}]}`, false},
		{"system_only_role", `{"model":"fixture","max_tokens":32,"messages":[{"role":"system","content":"not a native message role"}]}`, false},
		{"missing_native_max", `{"model":"fixture","messages":[{"role":"user","content":"hi"}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.want, PtcrysScopedClaudeWire([]byte(tc.body))) })
	}
}
