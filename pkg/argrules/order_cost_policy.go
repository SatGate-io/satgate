package argrules

import (
	"bytes"
	"encoding/json"
	"math/big"
)

// OrderCostPolicy is selected by the host for a verified tool origin. The
// zero policy keeps the legacy valuation; no token or caller can select it.
type OrderCostPolicy struct {
	RobinhoodMarketBuyAllowance bool
	// The host may bind the policy to the advertised name of a renamed tool.
	RobinhoodMarketBuyAlias string
}

func (p OrderCostPolicy) orderCost(tool string, args map[string]json.RawMessage) (OrderCost, OrderCostWhy) {
	if p.RobinhoodMarketBuyAllowance && p.RobinhoodMarketBuyAlias != "" && tool == p.RobinhoodMarketBuyAlias {
		tool = "place_crypto_order"
	}
	if cost, why, applies := p.marketBuyCost(tool, args); applies {
		return cost, why
	}
	return OrderMaxCost(tool, args)
}

// MarketBuyCostOfCall is also used for legacy dollar_amount spending and
// approval rules. A nonmatching order keeps the rule's original field logic.
func (p OrderCostPolicy) MarketBuyCostOfCall(params json.RawMessage, sentTool, orderTool string) (OrderCost, OrderCostWhy, bool) {
	if !p.RobinhoodMarketBuyAllowance || !inFoldedList([]string{"place_crypto_order"}, orderTool) {
		return OrderCost{}, OrderCostValued, false
	}
	args, ok := orderArgumentsOfCall(params, sentTool)
	if !ok {
		return OrderCost{}, WhyUnreadable, true
	}
	return p.marketBuyCost(orderTool, args)
}

func (p OrderCostPolicy) marketBuyCost(tool string, args map[string]json.RawMessage) (OrderCost, OrderCostWhy, bool) {
	if !p.RobinhoodMarketBuyAllowance || !inFoldedList([]string{"place_crypto_order"}, tool) ||
		!argIn(args, "side", []string{"buy"}) || !argIn(args, "type", []string{"market"}) {
		return OrderCost{}, OrderCostValued, false
	}
	raw, dollars := args["dollar_amount"]
	if !dollars {
		return OrderCost{}, OrderCostValued, false
	}
	if cost, why := OrderMaxCost(tool, args); !why.Valued() {
		return cost, why, true
	}
	// Multiply the unrounded input, then round up once to the USD cent grid.
	d, _ := argumentDecimal(bytes.TrimSpace(raw))
	cents := new(big.Rat).Mul(d.rat, big.NewRat(101, 1))
	whole, rem := new(big.Int).QuoRem(cents.Num(), cents.Denom(), new(big.Int))
	if rem.Sign() != 0 {
		whole.Add(whole, big.NewInt(1))
	}
	cost, why := costOf(new(big.Rat).SetFrac(whole, big.NewInt(100)))
	return cost, why, true
}
