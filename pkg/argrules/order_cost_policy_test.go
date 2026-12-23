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

// One number for every crypto buy by dollars. The plain controls take it from
// side, type and dollar_amount; the order-cost controls keep refusing what
// OrderMaxCost refuses and count the same number for the rest.
func TestCryptoDollarBuyOneNumber(t *testing.T) {
	const unread = -1 // the plain control reads its own field, as before
	for _, tc := range []struct {
		name, args string
		plain      int64
		cost       int64
		why        OrderCostWhy
	}{
		{"market", `"side":"buy","type":"market","dollar_amount":"1"`, 101000000, 101000000, ""},
		{"market rounds up", `"side":"buy","type":"market","dollar_amount":"1.005"`, 102000000, 102000000, ""},
		{"market beside a price", `"side":"buy","type":"market","dollar_amount":"1","limit_price":"5"`, 101000000, 0, WhyDollarsWithPrice},
		{"limit", `"side":"buy","type":"limit","dollar_amount":"1","limit_price":"5"`, 101000000, 101000000, ""},
		{"limit large", `"side":"buy","type":"limit","dollar_amount":"100","limit_price":"5"`, 10001000000, 10001000000, ""},
		{"limit without its price", `"side":"buy","type":"limit","dollar_amount":"1"`, 101000000, 101000000, ""},
		{"limit with a bad price", `"side":"buy","type":"limit","dollar_amount":"1","limit_price":"x"`, 101000000, 0, WhyDollarsWithPrice},
		{"limit with a stop price", `"side":"buy","type":"limit","dollar_amount":"1","limit_price":"5","stop_price":"4"`, 101000000, 0, WhyDollarsWithPrice},
		{"stop limit", `"side":"buy","type":"stop_limit","dollar_amount":"100","limit_price":"5","stop_price":"4"`, 10001000000, 10001000000, ""},
		{"stop loss", `"side":"buy","type":"stop_loss","dollar_amount":"100","stop_price":"4"`, 10100000000, 0, WhyDollarsWithPrice},
		{"stop loss without its price", `"side":"buy","type":"stop_loss","dollar_amount":"100"`, 10100000000, 10100000000, ""},
		{"type missing", `"side":"buy","dollar_amount":"100"`, 10100000000, 10100000000, ""},
		{"type null", `"side":"buy","type":null,"dollar_amount":"100"`, 10100000000, 10100000000, ""},
		{"type unknown", `"side":"buy","type":"twap","dollar_amount":"100"`, 10100000000, 10100000000, ""},
		{"type read two ways", `"side":"buy","type":"limit","TYPE":"market","dollar_amount":"100"`, 10100000000, 0, WhyUnreadable},
		{"letter case", `"side":"BUY","type":"Limit","dollar_amount":"100","limit_price":"5"`, 10001000000, 10001000000, ""},
		{"null quantity", `"side":"buy","type":"market","dollar_amount":"1","quantity":null`, 101000000, 0, WhyBothSizes},
		{"quantity that is no size", `"side":"buy","type":"market","dollar_amount":"1","quantity":"0"`, 101000000, 0, WhyBothSizes},
		{"dollars and coins", `"side":"buy","type":"market","dollar_amount":"1","quantity":"2"`, unread, 0, WhyBothSizes},
		{"coins", `"side":"buy","type":"market","quantity":"2"`, unread, 0, WhySharesToolNotYet},
		{"sell", `"side":"sell","type":"market","dollar_amount":"100"`, unread, 10000000000, ""},
		{"no side", `"type":"market","dollar_amount":"100"`, unread, 10000000000, ""},
		{"zero", `"side":"buy","type":"market","dollar_amount":"0"`, unread, 0, WhyNotAboveZero},
		{"negative", `"side":"buy","type":"limit","dollar_amount":"-1"`, unread, 0, WhyNotAboveZero},
		{"not a number", `"side":"buy","type":"market","dollar_amount":"1e2"`, unread, 0, WhyBadNumber},
		{"amount read two ways", `"side":"buy","type":"market","dollar_amount":"1","Dollar_Amount":"2"`, unread, 0, WhyUnreadable},
		{"above any limit", `"side":"buy","type":"market","dollar_amount":"9999999999"`, 1009999999899000000, 0, WhyCostTooLarge},
		{"too large for units", `"side":"buy","type":"market","dollar_amount":"99999999999999"`, unread, 0, WhyCostTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call := func(tool string) json.RawMessage {
				return json.RawMessage(`{"name":"` + tool + `","arguments":{` + tc.args + `}}`)
			}
			const tool = "place_crypto_order"
			on := OrderCostPolicy{RobinhoodMarketBuyAllowance: true}
			got, applies := on.DollarBuyCostOfCall(call(tool), tool, tool)
			if applies != (tc.plain != unread) || applies && got.Units != tc.plain {
				t.Errorf("plain controls count %d (applies %t), want %d", got.Units, applies, tc.plain)
			}
			cost, why := OrderMaxCostWithPolicyOfCall(call(tool), tool, tool, on)
			if cost.Units != tc.cost || why != tc.why {
				t.Errorf("order cost = %d %q, want %d %q", cost.Units, why, tc.cost, tc.why)
			}
			if _, applies := (OrderCostPolicy{}).DollarBuyCostOfCall(call(tool), tool, tool); applies {
				t.Error("an unverified route took the allowance")
			}
			const stock = "place_equity_order"
			if _, applies := on.DollarBuyCostOfCall(call(stock), stock, stock); applies {
				t.Error("a stock order took the crypto allowance")
			}
			verified, whyVerified := OrderMaxCostWithPolicyOfCall(call(stock), stock, stock, on)
			plain, whyPlain := OrderMaxCostOfCall(call(stock), stock, stock)
			if verified != plain || whyVerified != whyPlain {
				t.Error("a stock order changed its cost")
			}
			// Only type market may be settled against its signed fill.
			_, _, market := on.MarketBuyCostOfCall(call(tool), tool, tool)
			if want := tc.args[:len(`"side":"buy","type":"market"`)] == `"side":"buy","type":"market"` && tc.name != "coins"; market != want {
				t.Errorf("market buy = %t, want %t", market, want)
			}
		})
	}
}
