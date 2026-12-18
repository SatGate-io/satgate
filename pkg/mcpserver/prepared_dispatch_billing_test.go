package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"
)

type billingFrameRouter struct {
	*scriptedRouter
	stage func(context.Context, json.RawMessage) *GateRefusal
}

func (r billingFrameRouter) RequiresPreparedDispatch(context.Context, string, string) bool {
	return true
}

func (r billingFrameRouter) ForwardToolCallForTenant(ctx context.Context, tenant, tool string, params json.RawMessage, timeout time.Duration) (*Response, error) {
	frame, err := json.Marshal(Request{JSONRPC: "2.0", ID: json.RawMessage(`123`), Method: MethodToolsCall, Params: params})
	if err != nil {
		return nil, err
	}
	err = CheckToolFrameRelease(ctx, frame, preparedFrameRecorder(func(ctx context.Context, wire []byte) error {
		return AdmitPreparedDispatch(ctx, wire, r.stage)
	}))
	if err != nil {
		return nil, err
	}
	return r.scriptedRouter.ForwardToolCallForTenant(ctx, tenant, tool, params, timeout)
}

type billingDecisionRecorder struct {
	*eaRecorder
	publish func(json.RawMessage) error
}

func (r billingDecisionRecorder) PreparePendingDecision(ctx context.Context, d MCPDecision) (*MCPEvidence, json.RawMessage, error) {
	ev, err := r.RecordMCPDecision(ctx, d)
	if err != nil {
		return nil, nil, err
	}
	raw, err := json.Marshal(d)
	return ev, raw, err
}

func (r billingDecisionRecorder) PublishPendingDecision(_ context.Context, raw json.RawMessage) error {
	return r.publish(raw)
}

type billingOperationBudget struct {
	*InMemoryBudgetEnforcer
	ops []string
}

func (b *billingOperationBudget) Spend(ctx context.Context, budget, tool string, cost int64, id string) (*BudgetResult, error) {
	b.ops = append(b.ops, "spend")
	return b.InMemoryBudgetEnforcer.Spend(ctx, budget, tool, cost, id)
}

func (b *billingOperationBudget) Hold(ctx context.Context, budget, tool string, cost int64, id string, ttl time.Duration) (*BudgetResult, error) {
	b.ops = append(b.ops, "hold")
	return b.InMemoryBudgetEnforcer.Hold(ctx, budget, tool, cost, id, ttl)
}

func (b *billingOperationBudget) CommitHold(ctx context.Context, budget, id string) error {
	b.ops = append(b.ops, "commit")
	return b.InMemoryBudgetEnforcer.CommitHold(ctx, budget, id)
}

func (b *billingOperationBudget) ReleaseHold(ctx context.Context, budget, id string) error {
	b.ops = append(b.ops, "release")
	return b.InMemoryBudgetEnforcer.ReleaseHold(ctx, budget, id)
}

func TestPreparedDispatchDirectSpendPublishFailure(t *testing.T) {
	e := newEAEnv(t, eaOpts{gate: true, caveats: []func(*testing.T) string{eaControl(spendDoc200Day)}})
	budget := &billingOperationBudget{InMemoryBudgetEnforcer: e.proxy.budget.(*InMemoryBudgetEnforcer)}
	e.proxy.SetBudgetEnforcer(budget)
	var staged string
	e.proxy.SetUpstreamRouter(billingFrameRouter{e.rr, func(_ context.Context, raw json.RawMessage) *GateRefusal {
		if e.counter() == 0 {
			t.Fatal("no spend-window reservation at admission")
		}
		staged = string(raw)
		budget.ops = append(budget.ops, "ack")
		return nil
	}})
	e.proxy.SetEvidenceRecorder(billingDecisionRecorder{e.base, func(raw json.RawMessage) error {
		if staged == "" || staged != string(raw) || e.remaining() != 49 {
			t.Fatal("publication did not follow acknowledgement of the exact prepared parent and credit reservation")
		}
		budget.ops = append(budget.ops, "publish_error")
		return errors.New("fixture publication failure")
	}})
	resp := e.call(7, "place_crypto_order", `{"dollar_amount":1}`)
	if !eaIsProofUnavailable(resp) || string(resp.ID) != "7" {
		t.Fatalf("want proof_unavailable, got %+v", resp)
	}
	if rem, count := e.remaining(), e.counter(); e.rr.n != 0 || rem != 50 || count != 0 {
		t.Fatalf("want no sends, 50/50 credits, released window: sends=%d remaining=%d window=%d operations=%v", e.rr.n, rem, count, budget.ops)
	}
	if want := []string{"hold", "ack", "publish_error", "release"}; !reflect.DeepEqual(budget.ops, want) {
		t.Fatalf("billing/publication sequence = %v, want %v", budget.ops, want)
	}
}

func TestPreparedDispatchDirectSpendBillingFacts(t *testing.T) {
	type facts struct {
		Decision, Reason string
		Cost, Remaining  int64
		NotEvaluated     bool
	}
	project := func(d MCPDecision) facts {
		return facts{d.Decision, d.DecisionReason, d.CostCredits, d.RemainingCredits, d.BudgetNotEvaluated}
	}
	base := newEAEnv(t, eaOpts{})
	if r := base.call(7, "paid_read", `{}`); r.Error != nil || base.remaining() != 49 || len(base.base.decisions) != 1 {
		t.Fatalf("non-enrolled direct Spend fixture: %+v", r)
	}
	want := project(base.base.decisions[0])
	if want != (facts{"allowed", "budget_authorized", 1, 49, false}) {
		t.Fatalf("unexpected direct Spend facts: %+v", want)
	}

	e := newEAEnv(t, eaOpts{})
	budget := &billingOperationBudget{InMemoryBudgetEnforcer: e.proxy.budget.(*InMemoryBudgetEnforcer)}
	e.proxy.SetBudgetEnforcer(budget)
	var staged string
	e.proxy.SetUpstreamRouter(billingFrameRouter{e.rr, func(_ context.Context, raw json.RawMessage) *GateRefusal {
		staged = string(raw)
		budget.ops = append(budget.ops, "ack")
		return nil
	}})
	e.proxy.SetEvidenceRecorder(billingDecisionRecorder{e.base, func(raw json.RawMessage) error {
		if staged == "" || string(raw) != staged {
			t.Fatal("published a different parent from the one used for admission")
		}
		budget.ops = append(budget.ops, "publish")
		return nil
	}})
	if r := e.call(7, "paid_read", `{}`); r.Error != nil || e.rr.n != 1 || e.remaining() != 49 || len(e.base.decisions) != 1 {
		t.Fatalf("enrolled call fixture: %+v", r)
	}
	if got := project(e.base.decisions[0]); got != want {
		t.Fatalf("signed billing facts = %+v, want %+v", got, want)
	}
	if want := []string{"hold", "ack", "publish", "commit"}; !reflect.DeepEqual(budget.ops, want) {
		t.Fatalf("billing/publication sequence = %v, want %v", budget.ops, want)
	}
}
