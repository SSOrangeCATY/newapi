// Package ptcrys_pricing loads the restricted nominal-CNY retail projections
// certified for specific migrated billing groups. It does not import prices
// for purchase-identity or unsupported media routes.
package ptcrys_pricing

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/pkg/billingexpr"
)

const Prefix = "ptretail-"
const MaxManifest = 4 << 20

const ProtocolOpenAIText = "openai_text"
const ProtocolAnthropicMessages = "anthropic_messages"

var nameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$`)
var groupRE = regexp.MustCompile(`^pt(?:retail|sub)-[1-9][0-9]{0,14}$`)
var fingerprintRE = regexp.MustCompile(`^[a-f0-9]{64}$`)
var active atomic.Pointer[Manifest]
var ErrUnavailable = errors.New("verified group pricing is unavailable for this request")

type Period struct {
	Start int    `json:"start"`
	End   int    `json:"end"`
	Expr  string `json:"expr"`
}
type Rule struct {
	Protocol     string   `json:"protocol,omitempty"`
	Expr         string   `json:"expr"`
	Timezone     string   `json:"timezone,omitempty"`
	WeekdaysOnly bool     `json:"weekdays_only,omitempty"`
	Periods      []Period `json:"periods,omitempty"`
	location     *time.Location
}
type Manifest struct {
	Schema       int                        `json:"schema"`
	Purpose      string                     `json:"purpose"`
	Currency     string                     `json:"currency"`
	Scale        int64                      `json:"scale"`
	SourceSHA256 string                     `json:"source_sha256"`
	Groups       map[string]map[string]Rule `json:"groups"`
}

func Parse(raw []byte) (*Manifest, error) {
	if len(raw) < 1 || len(raw) > MaxManifest {
		return nil, ErrUnavailable
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	var m Manifest
	if d.Decode(&m) != nil || d.Decode(new(any)) != io.EOF || m.Schema != 1 || (m.Purpose != "replay_only" && m.Purpose != "runtime") || m.Currency != "CNY" || m.Scale < 1 || m.Scale > 100_000_000 || !fingerprintRE.MatchString(m.SourceSHA256) || len(m.Groups) > 1024 {
		return nil, ErrUnavailable
	}
	for n := m.Scale; n > 1; n /= 10 {
		if n%10 != 0 {
			return nil, ErrUnavailable
		}
	}
	validExpr := func(s, protocol string) bool {
		if len(s) == 0 || len(s) > 8192 {
			return false
		}
		got, trace, err := billingexpr.RunExpr(s, billingexpr.TokenParams{P: 1, C: 1, CR: 1, CC: 1, CC1h: 1, CC12h: 1, Len: 4})
		if err != nil || math.IsNaN(got) || math.IsInf(got, 0) || got < 0 || trace.BillingUnit != billingexpr.BillingUnitToken {
			return false
		}
		vars := billingexpr.UsedVars(s)
		for variable := range vars {
			switch variable {
			case "p", "c", "len", "cr", "cc", "tier":
			case "cc1h":
				if protocol != ProtocolAnthropicMessages {
					return false
				}
			case "cc12h":
				if protocol != ProtocolOpenAIText {
					return false
				}
			default:
				return false
			}
		}
		// A native Messages quote must explicitly price each independently
		// measured component rather than inherit a cache creation fallback.
		return protocol != ProtocolAnthropicMessages || (vars["p"] && vars["c"] && vars["cr"] && vars["cc"] && vars["cc1h"])
	}
	for group, rules := range m.Groups {
		if !groupRE.MatchString(group) || len(rules) < 1 || len(rules) > 1200 {
			return nil, ErrUnavailable
		}
		for model, rule := range rules {
			if rule.Protocol == "" {
				rule.Protocol = ProtocolOpenAIText
			}
			if (rule.Protocol != ProtocolOpenAIText && rule.Protocol != ProtocolAnthropicMessages) ||
				!nameRE.MatchString(model) || !validExpr(rule.Expr, rule.Protocol) || len(rule.Periods) > 32 {
				return nil, ErrUnavailable
			}
			if len(rule.Periods) > 0 {
				location, err := time.LoadLocation(rule.Timezone)
				if err != nil || rule.Timezone == "" || rule.Timezone == "Local" {
					return nil, ErrUnavailable
				}
				rule.location = location
			}
			last := 0
			for _, p := range rule.Periods {
				if p.Start < last || p.End <= p.Start || p.End > 86400 || !validExpr(p.Expr, rule.Protocol) {
					return nil, ErrUnavailable
				}
				last = p.End
			}
			rules[model] = rule
		}
	}
	return &m, nil
}

func (m *Manifest) Expression(group, model string, at time.Time, quotaPerUnit float64) (string, bool) {
	if m == nil || float64(m.Scale) != quotaPerUnit || at.IsZero() {
		return "", false
	}
	rule, found := m.Groups[group][model]
	if !found {
		return "", false
	}
	if rule.location != nil {
		local := at.In(rule.location)
		if !rule.WeekdaysOnly || (local.Weekday() != time.Saturday && local.Weekday() != time.Sunday) {
			second := local.Hour()*3600 + local.Minute()*60 + local.Second()
			for _, p := range rule.Periods {
				if second >= p.Start && second < p.End {
					return p.Expr, true
				}
			}
		}
	}
	return rule.Expr, true
}

func IsScoped(group string) bool {
	return strings.HasPrefix(group, Prefix) || strings.HasPrefix(group, "ptsub-")
}

// AllowEndpoint is a coarse admission gate, not an authorization or price lookup.
// A model's signed-off protocol is still checked before any request can be sent.
func AllowEndpoint(group, method, path string) bool {
	return allowEndpoint(active.Load(), group, method, path)
}

func allowEndpoint(m *Manifest, group, method, path string) bool {
	if !IsScoped(group) {
		return false
	}
	if method == http.MethodGet && path == "/v1/models" {
		return true // Model discovery independently filters each price and ACL.
	}
	if method != http.MethodPost || m == nil {
		return false
	}
	var protocol string
	switch path {
	case "/v1/chat/completions", "/v1/responses":
		protocol = ProtocolOpenAIText
	case "/v1/messages":
		protocol = ProtocolAnthropicMessages
	default:
		return false
	}
	for _, rule := range m.Groups[group] {
		if rule.Protocol == protocol {
			return true
		}
	}
	return false
}

// Lookup is for verified model discovery. Request admission must additionally
// match the protocol that the evaluated quote was approved to measure.
func Lookup(group, model string, at time.Time, scale float64) (expr string, managed bool, err error) {
	return lookup(active.Load(), group, model, at, scale, "")
}

func LookupForProtocol(group, model string, at time.Time, scale float64, protocol string) (expr string, managed bool, err error) {
	if protocol != ProtocolOpenAIText && protocol != ProtocolAnthropicMessages {
		if IsScoped(group) {
			return "", true, ErrUnavailable
		}
		return "", false, nil
	}
	return lookup(active.Load(), group, model, at, scale, protocol)
}

func lookup(m *Manifest, group, model string, at time.Time, scale float64, protocol string) (expr string, managed bool, err error) {
	if !IsScoped(group) {
		return "", false, nil
	}
	expr, ok := m.Expression(group, model, at, scale)
	if !ok || (protocol != "" && m.Groups[group][model].Protocol != protocol) {
		return "", true, ErrUnavailable
	}
	return expr, true, nil
}

// LoadFromEnv only accepts an exact digest and a non-writable-by-group/others
// operator manifest. No endpoint can replace pricing dynamically by uploading it.
func LoadFromEnv() error {
	path := os.Getenv("PTCRYS_RETAIL_PRICING_FILE")
	digest := os.Getenv("PTCRYS_RETAIL_PRICING_SHA256")
	if path == "" && digest == "" {
		return nil
	}
	if !fingerprintRE.MatchString(digest) {
		return ErrUnavailable
	}
	f, err := os.Open(path)
	if err != nil {
		return ErrUnavailable
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() > MaxManifest {
		return ErrUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxManifest+1))
	if err != nil || len(data) > MaxManifest {
		return ErrUnavailable
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != digest {
		return ErrUnavailable
	}
	configured, err := Parse(data)
	if err != nil || configured.Purpose != "runtime" {
		// A historical replay deliberately may contain incomplete components.
		// Even with a valid digest it must not be mounted as active pricing.
		return ErrUnavailable
	}
	active.Store(configured)
	return nil
}
