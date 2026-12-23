package argrules

import (
	"bytes"
	"encoding/json"
	"math/big"
	"strings"
)

// OrderCostPolicy is selected by the host for a verified tool origin. The
// zero policy keeps the legacy valuation; no token or caller can select it.
type OrderCostPolicy struct {
	RobinhoodMarketBuyAllowance bool
	// The host may bind the policy to the advertised name of a renamed tool.
	RobinhoodMarketBuyAlias string
}

// orderCost values a call for the controls that count an order at the most it
// can cost. Which calls it values, and why it refuses the rest, is OrderMaxCost's
// decision; on a verified route a crypto buy by dollars then counts dollarBuyCost.
func (p OrderCostPolicy) orderCost(tool string, args map[string]json.RawMessage) (OrderCost, OrderCostWhy) {
	if p.RobinhoodMarketBuyAllowance && p.RobinhoodMarketBuyAlias != "" && tool == p.RobinhoodMarketBuyAlias {
		tool = "place_crypto_order"
	}
	cost, why := OrderMaxCost(tool, args)
	if !why.Valued() {
		return cost, why
	}
	if buy, applies := p.dollarBuyCost(tool, args); applies {
		if buy.Units >= maxOrderCostUnits {
			return OrderCost{}, WhyCostTooLarge
		}
		return buy, OrderCostValued
	}
	return cost, why
}

// DollarBuyCostOfCall is what a crypto buy by dollars counts against a plain
// dollar_amount limit or approval rule on a verified route. It is false for
// every other call, and the control then reads its own field as it always did:
// this function never refuses an order. The prices beside dollar_amount are
// not read, so they cannot stop an order that fits the limit.
func (p OrderCostPolicy) DollarBuyCostOfCall(params json.RawMessage, sentTool, orderTool string) (OrderCost, bool) {
	if !p.RobinhoodMarketBuyAllowance || !inFoldedList([]string{"place_crypto_order"}, orderTool) {
		return OrderCost{}, false
	}
	args, ok := orderArgumentsOfCall(params, sentTool)
	if !ok {
		return OrderCost{}, false
	}
	return p.dollarBuyCost(orderTool, args)
}

// dollarBuyCost is the one number for a crypto buy by dollars, from side, type
// and dollar_amount alone:
//
//   - type limit or stop_limit: dollar_amount plus one cent. The debit is
//     capped at dollar_amount; fee rounding can add at most a cent.
//   - every other type, a missing or unknown one included: dollar_amount times
//     1.01, rounded up to the cent. A market order, and the market order a stop
//     triggers, can fill up to the 1% collar worse.
//
// An amount that is not a plain number above zero, or is too large for units,
// is left to the caller's own reading of the field.
func (p OrderCostPolicy) dollarBuyCost(tool string, args map[string]json.RawMessage) (OrderCost, bool) {
	if !p.RobinhoodMarketBuyAllowance || !inFoldedList([]string{"place_crypto_order"}, tool) || !argIn(args, "side", []string{"buy"}) {
		return OrderCost{}, false
	}
	for k := range args {
		if k != "dollar_amount" && strings.EqualFold(k, "dollar_amount") {
			return OrderCost{}, false
		}
	}
	// A real quantity makes this an order by coins. null, zero or text that is
	// not a number does not, and must not be a way around the allowance.
	if q, ok := argumentDecimal(bytes.TrimSpace(args["quantity"])); ok && q.rat.Sign() > 0 {
		return OrderCost{}, false
	}
	d, ok := argumentDecimal(bytes.TrimSpace(args["dollar_amount"]))
	if !ok || d.rat.Sign() <= 0 {
		return OrderCost{}, false
	}
	most := new(big.Rat)
	if argIn(args, "type", []string{"limit", "stop_limit"}) {
		most.Add(d.rat, big.NewRat(1, 100))
	} else {
		// Multiply the unrounded input, then round up once to the USD cent grid.
		cents := new(big.Rat).Mul(d.rat, big.NewRat(101, 1))
		whole, rem := new(big.Int).QuoRem(cents.Num(), cents.Denom(), new(big.Int))
		if rem.Sign() != 0 {
			whole.Add(whole, big.NewInt(1))
		}
		most.SetFrac(whole, big.NewInt(100))
	}
	units, ok := UnitsCeil(most)
	return OrderCost{Units: units}, ok
}

// MarketBuyCostOfCall applies only to a buy of type market. A host uses it to
// tell the orders whose signed fill can prove the exact debit from the other
// dollar buys; what an order counts is DollarBuyCostOfCall or the order cost.
func (p OrderCostPolicy) MarketBuyCostOfCall(params json.RawMessage, sentTool, orderTool string) (OrderCost, OrderCostWhy, bool) {
	if !p.RobinhoodMarketBuyAllowance || !inFoldedList([]string{"place_crypto_order"}, orderTool) {
		return OrderCost{}, OrderCostValued, false
	}
	args, ok := orderArgumentsOfCall(params, sentTool)
	if !ok {
		return OrderCost{}, WhyUnreadable, true
	}
	if _, dollars := args["dollar_amount"]; !dollars || !argIn(args, "side", []string{"buy"}) || !argIn(args, "type", []string{"market"}) {
		return OrderCost{}, OrderCostValued, false
	}
	cost, why := p.orderCost(orderTool, args)
	return cost, why, true
}
