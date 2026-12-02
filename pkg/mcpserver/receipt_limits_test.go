package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/satgate-io/satgate/pkg/macaroon"
	"github.com/satgate-io/satgate/pkg/toolcontrols"
)

// An allowed call covered by a day limit on order cost and a day shared-budget
// limit on dollar amount lists both, in the order checked, each with its own
// window total. The two limits count different bases, so the totals differ.
// Shared is set only on the budget entry. A refusal carries no list.
func TestAllowedCallListsEverySpendLimitItCounted(t *testing.T) {
	now := time.Date(2026, 11, 30, 21, 34, 0, 0, time.UTC)
	h := newClockedBudgetHarness(t, now)
	own := `{"tools":["place_crypto_order"],"field":"dollar_amount","max":"300","window":"day","value":"order_max_cost"}`
	shared := `{"tools":["place_crypto_order"],"field":"dollar_amount","max":"200","window":"day","budget":"` + budgetA + `"}`
	doc := `{"v":1,"spend_limits":[` + own + `,` + shared + `]}`
	svc, tok := sealedBudgetToken(t, "tenant-1", "own-1", bothTools, doc)
	seedLimitBases(t, h, svc, tok, now)

	// A crypto limit buy: order cost counts dollar_amount plus one cent, the
	// dollar-amount limit counts the field. Bases were seeded apart, so the
	// window totals cannot match.
	args := `{"side":"buy","type":"limit","symbol":"BTC-USD","dollar_amount":"2","limit_price":"30000"}`
	if r := h.call(t, tok, 1, "place_crypto_order", args); r.Error != nil {
		t.Fatalf("allowed call refused: %v", r.Error)
	}
	allowed := allowedDecision(t, h.rec)
	if allowed.ControlWindow != "day" || allowed.ControlLimit != "300" || allowed.ControlWindowTotal != "12.01" || !allowed.ControlShared {
		t.Fatalf("single fields = window %q limit %q total %q shared %v",
			allowed.ControlWindow, allowed.ControlLimit, allowed.ControlWindowTotal, allowed.ControlShared)
	}
	if len(allowed.ControlLimits) != 2 {
		t.Fatalf("ControlLimits = %+v, want both limits", allowed.ControlLimits)
	}
	want := []GateLimitReceipt{
		{Window: "day", Limit: "300", WindowTotal: "12.01", Unit: "USD", Counts: "order_max_cost"},
		{Window: "day", Limit: "200", WindowTotal: "42", Shared: true, Unit: "USD", Counts: "dollar_amount"},
	}
	for i := range want {
		if allowed.ControlLimits[i] != want[i] {
			t.Fatalf("entry %d = %+v, want %+v", i, allowed.ControlLimits[i], want[i])
		}
	}
	raw, err := json.Marshal(allowed)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), budgetA) {
		t.Fatal("decision carries a budget id")
	}

	// The shared budget has $42 of $200. $159 more is over it; the order-cost
	// limit still has room. The refusal carries no list.
	over := `{"side":"buy","type":"limit","symbol":"BTC-USD","dollar_amount":"159","limit_price":"30000"}`
	if r := h.call(t, tok, 2, "place_crypto_order", over); r.Error == nil {
		t.Fatal("over-limit call was allowed")
	}
	var denied int
	for _, d := range h.rec.decisions {
		if d.Decision != "denied" {
			continue
		}
		denied++
		if len(d.ControlLimits) != 0 {
			t.Fatalf("refusal carries a limit list: %+v", d.ControlLimits)
		}
	}
	if denied == 0 {
		t.Fatal("refusal was not recorded")
	}
}

// A call covered by one limit has one entry, equal to the single fields.
func TestOneSpendLimitEntryMatchesTheSingleFields(t *testing.T) {
	h := newSpendHarness(t, spendDoc200Day)
	if r := h.call(t, 1, "place_crypto_order", order("120.5")); r.Error != nil {
		t.Fatal(r.Error)
	}
	allowed := allowedDecision(t, h.rec)
	if len(allowed.ControlLimits) != 1 {
		t.Fatalf("ControlLimits = %+v, want one entry", allowed.ControlLimits)
	}
	e := allowed.ControlLimits[0]
	if e.Window != allowed.ControlWindow || e.Limit != allowed.ControlLimit || e.WindowTotal != allowed.ControlWindowTotal || e.Shared != allowed.ControlShared {
		t.Fatalf("entry %+v does not match single fields window %q limit %q total %q shared %v",
			e, allowed.ControlWindow, allowed.ControlLimit, allowed.ControlWindowTotal, allowed.ControlShared)
	}
	if e.Window != "day" || e.Limit != "200" || e.WindowTotal != "120.5" || e.Shared {
		t.Fatalf("entry = %+v", e)
	}
}

// mergeGateDetail keeps the earlier gate's list when it is set, like pick.
func TestMergeGateDetailKeepsTheFirstLimits(t *testing.T) {
	first := []GateLimitReceipt{{Window: "day", Limit: "300", WindowTotal: "12.01"}}
	second := []GateLimitReceipt{{Window: "week", Limit: "200", WindowTotal: "42", Shared: true}}
	got := mergeGateDetail(GateReceiptDetail{Limits: first, Window: "day"}, GateReceiptDetail{Limits: second, Window: "week"})
	if len(got.Limits) != 1 || got.Limits[0] != first[0] {
		t.Fatalf("kept %+v, want the first gate's list", got.Limits)
	}
	if got.Window != "day" {
		t.Fatalf("window = %q, want the first gate's", got.Window)
	}
	got = mergeGateDetail(GateReceiptDetail{Window: "day"}, GateReceiptDetail{Limits: second})
	if len(got.Limits) != 1 || got.Limits[0] != second[0] {
		t.Fatalf("empty earlier list did not take the later one: %+v", got.Limits)
	}
}

// A refusal does not copy a limit list onto the decision, even when the
// refusing gate put one on its detail, and even when an admitted detail is
// already on the context.
func TestRefusalDoesNotCopyALimitList(t *testing.T) {
	proxy, _, _ := newArgProxy(t)
	proxy.SetUpstreamRouter(&scriptedRouter{})
	rec := &lockedRecorder{}
	proxy.SetEvidenceRecorder(rec)
	limits := []GateLimitReceipt{{Window: "day", Limit: "300", WindowTotal: "9", Shared: true}}
	proxy.SetCallGate(gateFunc(func(context.Context, GateCall) (*GateAdmission, error) {
		return &GateAdmission{Refusal: &GateRefusal{
			Code:    toolcontrols.DenialCodeSpendLimit,
			Message: "no",
			Detail: GateReceiptDetail{
				DenialCode: toolcontrols.DenialCodeSpendLimit,
				Window:     "day",
				Limit:      "300",
				Limits:     limits,
			},
		}}, nil
	}))
	_, tok := mintBudgetToken(t, argTestRoot, bothTools, "tenant-1", "budget-spend", "50")
	resp, err := proxy.handleRequest(context.Background(), argCall(1, tok, "place_crypto_order", order("2")))
	if err != nil || resp == nil || resp.Error == nil {
		t.Fatalf("handleRequest: resp=%v err=%v", resp, err)
	}
	if len(rec.decisions) != 1 {
		t.Fatalf("decisions = %d", len(rec.decisions))
	}
	if rec.decisions[0].Decision != "denied" || len(rec.decisions[0].ControlLimits) != 0 {
		t.Fatalf("refusal decision carries a list: %+v", rec.decisions[0].ControlLimits)
	}

	ctx := withGateDetail(context.Background(), GateReceiptDetail{
		Window: "day", Limit: "200", WindowTotal: "2", Shared: true, Limits: limits,
	})
	if _, err := proxy.recordMCPDecision(ctx, argCall(2, tok, "place_crypto_order", order("2")), &TokenInfo{
		TenantID: "tenant-1", TokenID: "tok", BudgetID: "budget-spend",
	}, "place_crypto_order", MCPDecision{Decision: "denied", DecisionReason: "policy_denied"}); err != nil {
		t.Fatal(err)
	}
	last := rec.decisions[len(rec.decisions)-1]
	if last.Decision != "denied" || len(last.ControlLimits) != 0 {
		t.Fatalf("context detail copied onto a refusal: %+v", last.ControlLimits)
	}
}

func newClockedBudgetHarness(t *testing.T, now time.Time) *budgetHarness {
	t.Helper()
	h := newBudgetHarness(t)
	h.store = toolcontrols.NewMemoryStore(func() time.Time { return now })
	gate := newTestSpendGate(h.store)
	gate.now = func() time.Time { return now }
	h.proxy.SetCallGate(gate)
	return h
}

func seedLimitBases(t *testing.T, h *budgetHarness, svc *macaroon.Service, tok string, now time.Time) {
	t.Helper()
	mac, err := svc.Decode(tok)
	if err != nil {
		t.Fatal(err)
	}
	limits, err := toolcontrols.CollectSealed(mac.Caveats, svc.BudgetSealedPrefix(mac))
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range limits {
		if !l.Covers("place_crypto_order") {
			continue
		}
		base := int64(10 * units) // order-cost counter starts at $10
		if l.Budget != "" {
			base = 40 * units // shared dollar-amount counter starts at $40
		}
		key := counterKey("tenant-1", counterName(l), windowIDOf(l, now))
		_, _, end := l.WindowBounds(now)
		out, err := h.store.Reserve(context.Background(), toolcontrols.Reservation{
			Key: key, CallID: "seed-" + l.ID, Units: base, Max: l.MaxUnits(), ExpiresAt: end.Add(counterGrace),
		})
		if err != nil || out.Status != toolcontrols.Reserved || out.Total != base {
			t.Fatalf("seed %s: %+v %v", l.Max, out, err)
		}
	}
}

func allowedDecision(t *testing.T, rec *lockedRecorder) *MCPDecision {
	t.Helper()
	for i := range rec.decisions {
		if rec.decisions[i].Decision == "allowed" {
			return &rec.decisions[i]
		}
	}
	t.Fatal("no allowed decision")
	return nil
}
