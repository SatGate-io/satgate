package mcpserver

import "github.com/satgate-io/satgate/pkg/argrules"

// OrderCostPolicySelector maps a verified router origin to its monetary policy.
// It must be safe for concurrent calls. A missing or uncertain route never
// enters the selector.
type OrderCostPolicySelector func(ToolOrigin) argrules.OrderCostPolicy

func (s OrderCostPolicySelector) ForOrigin(origin ToolOrigin) argrules.OrderCostPolicy {
	if s == nil || !origin.Listed || origin.Err != nil {
		return argrules.OrderCostPolicy{}
	}
	return s(origin)
}

// SetOrderCostPolicy sets the selector for argument caps and the stateful
// gates. Set it before serving requests. Nil preserves legacy valuation.
func (p *Proxy) SetOrderCostPolicy(selector OrderCostPolicySelector) {
	p.orderCostPolicy = selector
}

// MarketBuyCost returns the route's selected order cost, if applicable.
func (c GateCall) MarketBuyCost() (argrules.OrderCost, argrules.OrderCostWhy, bool) {
	if c.Origin.Listed && c.Origin.Err == nil {
		return c.OrderCostPolicy.MarketBuyCostOfCall(c.Params, c.Tool, c.Origin.Original)
	}
	return argrules.OrderCost{}, argrules.OrderCostValued, false
}

func (c GateCall) orderCost(fallback string) (argrules.OrderCost, argrules.OrderCostWhy) {
	if cost, why, applies := c.MarketBuyCost(); applies {
		return cost, why
	}
	return argrules.OrderMaxCostOfCall(c.Params, c.Tool, fallback)
}
