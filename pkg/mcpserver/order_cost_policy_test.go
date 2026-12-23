package mcpserver

import (
	"context"
	"math/big"
	"strings"
	"testing"

	"github.com/satgate-io/satgate/pkg/argrules"
	"github.com/satgate-io/satgate/pkg/toolcontrols"
)

func marketPolicyForTest(origin ToolOrigin) argrules.OrderCostPolicy {
	return argrules.OrderCostPolicy{RobinhoodMarketBuyAllowance: origin.Service == "robinhood"}
}

func TestMarketBuyAllowancePerOrderRouter(t *testing.T) {
	capDoc := `{"v":1,"rules":[{"tool":"place_crypto_order","shapes":[{"order":{"max_cost":"1"}}]}]}`
	for _, tc := range []struct {
		service string
		denied  bool
	}{{"robinhood", true}, {"other", false}} {
		t.Run(tc.service, func(t *testing.T) {
			p, _, _ := newArgProxy(t)
			router := &originRouter{origins: map[string]ToolOrigin{ocCrypto: {Listed: true, Service: tc.service, Original: ocCrypto}}}
			p.SetUpstreamRouter(router)
			p.SetOrderCostPolicy(marketPolicyForTest)
			_, token := argToken(t, ocCrypto, capDoc)
			args := order("1")
			got := runCall(t, p, argCall(1, token, ocCrypto, args))
			if tc.denied {
				assertArgDenied(t, got, ocCrypto, "order")
				if router.forwarded() != 0 {
					t.Fatal("over-cap order forwarded")
				}
			} else if got.denied || router.forwarded() != 1 || router.seen[0] != string(ocParams(ocCrypto, args)) {
				t.Fatalf("other venue did not receive original order: %v", got.resp.Error)
			}
		})
	}
}

func TestMarketBuyAllowanceSpendingAndAsk(t *testing.T) {
	origin := ToolOrigin{Listed: true, Service: "robinhood", Original: ocCrypto}
	call := GateCall{Tool: ocCrypto, Params: ocParams(ocCrypto, order("1")), Origin: origin,
		OrderCostPolicy: marketPolicyForTest(origin), Now: ocNow, RequestID: "one"}
	ctx := context.Background()
	for _, test := range []struct {
		name     string
		doc      func(string) string
		ask      string
		counters int
	}{
		{"value", func(max string) string { return ocAllLimitsDoc(ocCrypto, max) }, ocApprovalDoc(ocCrypto, "1"), 5},
		{"field", func(max string) string {
			return strings.Replace(ocLimitDoc(0, ocCrypto, max), `,"value":"order_max_cost"`, "", 1)
		}, strings.Replace(ocApprovalDoc(ocCrypto, "1"), `,"value":"order_max_cost"`, "", 1), 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := toolcontrols.NewMemoryStore(ocClock)
			spend := newTestSpendGate(store)
			call := call
			call.Token = ocToken(t, test.doc("1"))
			adm, err := spend.Admit(ctx, call)
			if err != nil || adm == nil || adm.Refusal == nil || adm.Refusal.Code != toolcontrols.DenialCodeSpendLimit {
				t.Fatalf("entered amount would fit, allowance must not: %+v %v", adm, err)
			}
			for _, total := range ocTotals(store) {
				if total != 0 {
					t.Fatal("refused order spent from a counter")
				}
			}
			store = toolcontrols.NewMemoryStore(ocClock)
			spend = newTestSpendGate(store)
			call.Token = ocToken(t, test.doc("1.01"))
			adm, err = spend.Admit(ctx, call)
			if err != nil || adm == nil || adm.Refusal != nil {
				t.Fatalf("exact cost should fit: %+v %v", adm, err)
			}
			if totals := ocTotals(store); len(totals) != test.counters || !ocAllEqual(totals, 101000000) {
				t.Fatalf("wrong counter totals: %v", totals)
			}
			adm.Settle(ctx, GateOutcome{})
			if totals := ocTotals(store); !ocAllEqual(totals, 0) {
				t.Fatalf("unsent totals: %v", totals)
			}
			call.Token = ocToken(t, test.ask)
			approvals := toolcontrols.NewMemoryApprovalStore()
			adm, err = NewApprovalGate(approvals, nil).Admit(ctx, call)
			if err != nil || adm == nil || adm.Refusal == nil || adm.Refusal.Code != toolcontrols.DenialCodeApprovalRequired {
				t.Fatalf("should hold at $1: %+v %v", adm, err)
			}
			rows := approvals.Rows()
			want, err := toolcontrols.CallHash(call.Token.TokenID, call.Tool, call.Params)
			if err != nil || len(rows) != 1 || rows[0].CallHash != want {
				t.Fatalf("changed call identity: %v", err)
			}
			call.Token = ocToken(t, strings.Replace(test.ask, `"above":"1"`, `"above":"1.01"`, 1))
			if adm, err := NewApprovalGate(approvals, nil).Admit(ctx, call); err != nil || adm != nil {
				t.Fatalf("equal threshold must not hold: %+v %v", adm, err)
			}
		})
	}
}

// Every type of crypto buy by dollars against every control on a verified
// route, and the same order on an unverified one.
func TestCryptoDollarBuyEveryControl(t *testing.T) {
	ctx := context.Background()
	plain := func(doc string) string { return strings.ReplaceAll(doc, `,"value":"order_max_cost"`, "") }
	for _, tc := range []struct {
		name, args string
		want       string // what a $100 buy counts
		refused    bool   // the order-cost controls refuse it
		legacy     string // what the order-cost controls count on an unverified route; "" when they refuse
	}{
		{"market", `"type":"market"`, "101", false, "100"},
		{"limit", `"type":"limit","limit_price":"5"`, "100.01", false, "100.01"},
		{"stop-limit", `"type":"stop_limit","limit_price":"5","stop_price":"4"`, "100.01", false, "100.01"},
		{"stop", `"type":"stop_loss","stop_price":"4"`, "101", true, ""},
		{"no-type-beside-a-price", `"limit_price":"5"`, "101", true, ""},
		{"no-type", ``, "101", false, "100"},
		{"unknown-type", `"type":"twap"`, "101", false, "100"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := `{"side":"buy","symbol":"BTC","dollar_amount":"100"`
			if tc.args != "" {
				args += "," + tc.args
			}
			origin := ToolOrigin{Listed: true, Service: "robinhood", Original: ocCrypto}
			for _, verified := range []bool{true, false} {
				call := GateCall{Tool: ocCrypto, Params: ocParams(ocCrypto, args+"}"), Origin: origin, Now: ocNow, RequestID: "one"}
				if verified {
					call.OrderCostPolicy = marketPolicyForTest(origin)
				}
				type control struct {
					basis, want string
					refused     bool
					doc         func(string) string
				}
				controls := []control{{"order_max_cost", tc.want, tc.refused, func(d string) string { return d }}, {"plain", tc.want, false, plain}}
				if !verified {
					controls[0].want, controls[0].refused, controls[1].want = tc.legacy, tc.legacy == "", "100"
				}
				for _, c := range controls {
					units, less := int64(0), ""
					if !c.refused {
						r, _ := new(big.Rat).SetString(c.want)
						units, _ = argrules.UnitsCeil(r)
						less = formatUnits(units - 1)
					}
					for i, kind := range ocLimitKinds {
						at := func(max string) (*GateAdmission, *toolcontrols.MemoryStore) {
							store := toolcontrols.NewMemoryStore(ocClock)
							call.Token = ocToken(t, c.doc(ocLimitDoc(i, ocCrypto, max)))
							adm, err := newTestSpendGate(store).Admit(ctx, call)
							if err != nil || adm == nil {
								t.Fatalf("%s %s: %+v %v", c.basis, kind.name, adm, err)
							}
							return adm, store
						}
						if c.refused {
							if adm, _ := at("1000"); adm.Refusal == nil || !strings.Contains(adm.Refusal.Message, string(argrules.WhyDollarsWithPrice)) {
								t.Errorf("verified=%t %s %s: the order was not refused for its price", verified, c.basis, kind.name)
							}
							continue
						}
						if adm, store := at(c.want); adm.Refusal != nil || !ocAllEqual(ocTotals(store), units) || len(ocTotals(store)) != 1 {
							t.Errorf("verified=%t %s %s: %+v counted %v, want %d", verified, c.basis, kind.name, adm.Refusal, ocTotals(store), units)
						}
						adm, store := at(less)
						if adm.Refusal == nil || !ocAllEqual(ocTotals(store), 0) {
							t.Errorf("verified=%t %s %s: one unit less admitted the order", verified, c.basis, kind.name)
							continue
						}
						if verified && adm.Refusal.Data["cost"] != formatUnits(units) {
							t.Errorf("%s %s: refusal cost = %v, want %s", c.basis, kind.name, adm.Refusal.Data["cost"], c.want)
						}
						if !verified && c.basis == "plain" && adm.Refusal.Data["cost"] != nil {
							t.Errorf("%s: an unverified route's refusal gained a cost", kind.name)
						}
					}
					ask := func(above string) string {
						call.Token = ocToken(t, c.doc(ocApprovalDoc(ocCrypto, above)))
						adm, err := NewApprovalGate(toolcontrols.NewMemoryApprovalStore(), nil).Admit(ctx, call)
						if err != nil {
							t.Fatal(err)
						}
						return ocRefusalCode(adm)
					}
					if c.refused {
						if got := ask("1000"); got != toolcontrols.DenialCodeApprovalUnreadable {
							t.Errorf("verified=%t %s ask-me = %q", verified, c.basis, got)
						}
					} else if got, over := ask(c.want), ask(less); got != "" || over != toolcontrols.DenialCodeApprovalRequired {
						t.Errorf("verified=%t %s ask-me at the cost = %q, one unit under it = %q", verified, c.basis, got, over)
					}
					if c.basis == "plain" {
						continue
					}
					perOrder := func(max string) bool {
						return argrules.CheckWithOrderCostPolicy(ocCapRules(t, ocCrypto, max), ocCrypto, call.Params, call.OrderCostPolicy) == nil
					}
					if c.refused {
						if perOrder("1000") {
							t.Errorf("verified=%t: the per-order cap admitted an order it cannot count", verified)
						}
					} else if !perOrder(c.want) || perOrder(less) {
						t.Errorf("verified=%t: the per-order cap does not count %s", verified, c.want)
					}
				}
			}
		})
	}
}
