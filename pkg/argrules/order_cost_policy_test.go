package argrules

import (
	"encoding/json"
	"testing"
)

func TestRobinhoodMarketBuyAllowance(t *testing.T) {
	p := OrderCostPolicy{RobinhoodMarketBuyAllowance: true}
	for _, tc := range []struct {
		name, args string
		units      int64
		why        OrderCostWhy
	}{
		{"exact", `{"side":"buy","type":"market","dollar_amount":"1.00"}`, 101000000, OrderCostValued},
		{"fractional-cent", `{"side":"buy","type":"market","dollar_amount":0.000000011}`, 1000000, OrderCostValued},
		{"one-cent-uplift-rounds-up", `{"side":"buy","type":"market","dollar_amount":"0.01"}`, 2000000, OrderCostValued},
		{"above-cent-grid", `{"side":"buy","type":"market","dollar_amount":"1.000000001"}`, 102000000, OrderCostValued},
		{"sell", `{"side":"sell","type":"market","dollar_amount":"2.00"}`, 200000000, OrderCostValued},
		{"limit", `{"side":"buy","type":"limit","dollar_amount":"2.00","limit_price":"6.00"}`, 201000000, OrderCostValued},
		{"overflow", `{"side":"buy","type":"market","dollar_amount":"9999999999"}`, 0, WhyCostTooLarge},
		{"ambiguous", `{"side":"buy","type":"market","dollar_amount":"1","DOLLAR_AMOUNT":"0"}`, 0, WhyUnreadable},
		{"duplicate", `{"side":"buy","type":"market","dollar_amount":"1","dollar_amount":"0"}`, 0, WhyUnreadable},
		{"quantity", `{"side":"buy","type":"market","quantity":"1"}`, 0, WhySharesToolNotYet},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params := json.RawMessage(`{"name":"place_crypto_order","arguments":` + tc.args + `}`)
			got, why := OrderMaxCostWithPolicyOfCall(params, "place_crypto_order", "place_crypto_order", p)
			if got.Units != tc.units || why != tc.why {
				t.Fatalf("got %+v, %q; want %d, %q", got, why, tc.units, tc.why)
			}
		})
	}
}
