// This verifier is an offline migration tool. It evaluates private, sampled
// consumption through New API's native usage normalizer and expression engine.
// Output contains aggregate counters only, NEVER rows, amounts or group IDs.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	pricing "github.com/QuantumNous/new-api/setting/ptcrys_pricing"
	"github.com/shopspring/decimal"
)

type entry struct {
	Group          string    `json:"group"`
	Model          string    `json:"model"`
	At             time.Time `json:"at"`
	Input          int       `json:"input"`
	Output         int       `json:"output"`
	Read           int       `json:"read"`
	Write          int       `json:"write"`
	Write12h       int       `json:"write12h"`
	GroupRatio     string    `json:"ratio"`
	RawExpected    string    `json:"raw"`
	ActualExpected string    `json:"actual"`
}

func run() error {
	if len(os.Args) != 3 {
		return fmt.Errorf("expected manifest and JSON lines")
	}
	raw, err := os.ReadFile(os.Args[1])
	if err != nil {
		return err
	}
	m, err := pricing.Parse(raw)
	if err != nil {
		return err
	}
	data, err := os.Open(os.Args[2])
	if err != nil {
		return err
	}
	defer data.Close()
	rows := bufio.NewScanner(data)
	counts := map[string]int{}
	tolerance := decimal.RequireFromString("0.00000001")
	for rows.Scan() {
		var e entry
		if json.Unmarshal(rows.Bytes(), &e) != nil || e.Input < 0 || e.Output < 0 || e.Read < 0 || e.Write < 0 || e.Write12h < 0 || e.Write12h > e.Write {
			return fmt.Errorf("invalid replay row")
		}
		expr, ok := m.Expression(e.Group, e.Model, e.At, float64(m.Scale))
		if !ok {
			return fmt.Errorf("replay price not available")
		}
		ratio, err := decimal.NewFromString(e.GroupRatio)
		if err != nil || ratio.IsNegative() {
			return fmt.Errorf("invalid ratio")
		}
		r := ratio.InexactFloat64()
		rawExpected, err := decimal.NewFromString(e.RawExpected)
		if err != nil {
			return err
		}
		actualExpected, err := decimal.NewFromString(e.ActualExpected)
		if err != nil {
			return err
		}
		params := service.BuildTieredTokenParams(&dto.Usage{PromptTokens: e.Input + e.Read + e.Write, CompletionTokens: e.Output,
			PromptTokensDetails: dto.InputTokenDetails{CachedTokens: e.Read, CacheWriteTokens: e.Write, CacheWriteTokensDetails: &dto.CacheWriteTokenDetails{TTL12hTokens: e.Write12h, TTL30mTokens: e.Write - e.Write12h}}}, false, billingexpr.UsedVars(expr))
		rawCost, trace, err := billingexpr.RunExpr(expr, params)
		if err != nil {
			return err
		}
		rawCNY := decimal.NewFromFloat(rawCost).Shift(-6)
		debit, err := billingexpr.QuotaRoundStrict(rawCost / 1_000_000 * float64(m.Scale) * r)
		if err != nil {
			return err
		}
		counts["sample_rows"]++
		if e.Read > 0 {
			counts["cache_read_rows"]++
		}
		if e.Write > 0 {
			counts["cache_write_rows"]++
		}
		if trace.MatchedTier != "base" {
			counts["context_tier_rows"]++
		}
		if rawCNY.Sub(rawExpected).Abs().LessThanOrEqual(tolerance) {
			counts["pre_multiplier_cost_matches"]++
		}
		if int64(debit) == actualExpected.Mul(decimal.NewFromInt(m.Scale)).Round(0).IntPart() {
			counts["wallet_units_match"]++
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(counts)
}
func main() {
	if run() != nil {
		fmt.Fprintln(os.Stderr, "private pricing replay failed")
		os.Exit(1)
	}
}
