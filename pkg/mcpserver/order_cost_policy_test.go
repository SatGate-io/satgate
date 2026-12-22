package mcpserver

import (
	"context"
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
