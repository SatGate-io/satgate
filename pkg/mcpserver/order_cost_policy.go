package mcpserver

import (
	"context"

	"github.com/satgate-io/satgate/pkg/argrules"
)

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
	if selector == nil {
		p.orderCostPolicy = nil
		return
	}
	p.SetRoutedOrderCostPolicy(func(_ context.Context, _, _ string, origin ToolOrigin) argrules.OrderCostPolicy {
		return selector.ForOrigin(origin)
	})
}

// RoutedOrderCostPolicySelector can verify provider identity on the pinned
// route. The two strings are the verified tenant and the advertised tool.
type RoutedOrderCostPolicySelector func(context.Context, string, string, ToolOrigin) argrules.OrderCostPolicy

// SetRoutedOrderCostPolicy must be called before serving requests.
func (p *Proxy) SetRoutedOrderCostPolicy(selector RoutedOrderCostPolicySelector) {
	p.orderCostPolicy = selector
}

// MarketBuyCost applies only to a buy of type market on a verified route. It
// says which orders a host may settle against a signed fill, not what the plain
// controls count: that is DollarBuyCost.
func (c GateCall) MarketBuyCost() (argrules.OrderCost, argrules.OrderCostWhy, bool) {
	if c.Origin.Listed && c.Origin.Err == nil {
		return c.OrderCostPolicy.MarketBuyCostOfCall(c.Params, c.Tool, c.Origin.Original)
	}
	return argrules.OrderCost{}, argrules.OrderCostValued, false
}

// DollarBuyCost is what a crypto buy by dollars counts against a plain
// dollar_amount limit or approval rule on a verified route, whatever its type.
func (c GateCall) DollarBuyCost() (argrules.OrderCost, bool) {
	if c.Origin.Listed && c.Origin.Err == nil {
		return c.OrderCostPolicy.DollarBuyCostOfCall(c.Params, c.Tool, c.Origin.Original)
	}
	return argrules.OrderCost{}, false
}

func (c GateCall) orderCost(fallback string) (argrules.OrderCost, argrules.OrderCostWhy) {
	if cost, why, applies := c.MarketBuyCost(); applies {
		return cost, why
	}
	if c.Origin.Listed && c.Origin.Err == nil {
		return argrules.OrderMaxCostWithPolicyOfCall(c.Params, c.Tool, fallback, c.OrderCostPolicy)
	}
	return argrules.OrderMaxCostOfCall(c.Params, c.Tool, fallback)
}
