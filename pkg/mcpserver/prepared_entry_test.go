package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"
)

type ownedFrameRouter struct {
	*scriptedRouter
	forward func(context.Context) (*Response, error)
}

func (ownedFrameRouter) RequiresPreparedEntry(context.Context, string, string) bool { return true }

func (r ownedFrameRouter) ForwardToolCallForTenant(ctx context.Context, _, _ string, _ json.RawMessage, _ time.Duration) (*Response, error) {
	return r.forward(ctx)
}

type ownedFrameBudget struct {
	*billingOperationBudget
	holdID string
}

type ownedFrameRecorder struct{ billingDecisionRecorder }

func (ownedFrameRecorder) RecordWindowedCall(context.Context, MCPWindowedCall) (*MCPEvidence, error) {
	return nil, errors.New("unexpected windowed decision")
}

func (b *ownedFrameBudget) Hold(ctx context.Context, budget, tool string, cost int64, id string, ttl time.Duration) (*BudgetResult, error) {
	b.holdID = id
	return b.billingOperationBudget.Hold(ctx, budget, tool, cost, id, ttl)
}

func (b *ownedFrameBudget) ReleaseHold(ctx context.Context, budget, id string) error {
	if ctx.Err() != nil || id != b.holdID || id == "" {
		return errors.New("wrong or cancelled release")
	}
	return b.billingOperationBudget.ReleaseHold(ctx, budget, id)
}

func (b *ownedFrameBudget) PreparePendingBudget(_ context.Context, r PendingRecord) (json.RawMessage, error) {
	return json.Marshal(r.RequestID)
}

func (b *ownedFrameBudget) SettlePendingBudget(ctx context.Context, w PendingWork) error {
	if ctx.Err() != nil || w.Record.RequestID != b.holdID || w.Record.ID != b.holdID {
		return errors.New("wrong or cancelled settlement")
	}
	return b.CommitHold(ctx, w.Record.BudgetID, w.Record.RequestID)
}

func TestPreparedEntryFrozenFrame(t *testing.T) {
	state := &preparedEntry{
		receipt:       json.RawMessage(`{"receipt":"provisional"}`),
		commitTimeout: time.Second,
		enter:         func(context.Context) error { return nil },
	}
	ctx := context.WithValue(t.Context(), preparedEntryKey{}, state)
	wire := []byte(`{"method":"tools/call","id":1}`)
	if EnterPreparedDispatch(ctx, wire) == nil {
		t.Fatal("unfrozen frame entered")
	}
	raw := PreparedEntryReceipt(ctx)
	raw[0] = '!'
	if PreparedEntryReceipt(ctx)[0] != '{' {
		t.Fatal("router mutated the provisional receipt")
	}
	if err := FreezePreparedEntry(ctx, wire); err != nil {
		t.Fatal(err)
	}
	wire[len(wire)-2] = '2'
	if FreezePreparedEntry(ctx, wire) == nil || EnterPreparedDispatch(ctx, wire) == nil {
		t.Fatal("router replaced the frozen frame")
	}
	wire[len(wire)-2] = '1'
	if err := EnterPreparedDispatch(ctx, wire); err != nil {
		t.Fatal(err)
	}
	if EnterPreparedDispatch(ctx, wire) == nil || PreparedEntryReceipt(ctx) != nil {
		t.Fatal("entered call can be reused")
	}
}

func TestPreparedEntryBilling(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		sign, journal, enter, cancel bool
	}{
		{name: "unsent"},
		{name: "unsent-cancelled", sign: true, journal: true, cancel: true},
		{name: "entered-write-error", enter: true},
		{name: "entered-disconnected", sign: true, journal: true, enter: true, cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEAEnv(t, eaOpts{})
			var cancel context.CancelFunc
			e.ctx, cancel = context.WithCancel(t.Context())
			defer cancel()
			budget := &ownedFrameBudget{billingOperationBudget: &billingOperationBudget{InMemoryBudgetEnforcer: e.proxy.budget.(*InMemoryBudgetEnforcer)}}
			e.proxy.SetBudgetEnforcer(budget)
			var provisional json.RawMessage
			publish := 0
			e.proxy.SetEvidenceRecorder(ownedFrameRecorder{billingDecisionRecorder{e.base, func(raw json.RawMessage) error {
				if string(raw) != string(provisional) {
					t.Fatal("published different receipt bytes")
				}
				var d MCPDecision
				if err := json.Unmarshal(raw, &d); err != nil || d.DecisionReason != "budget_authorized" || d.CostCredits != 1 || d.RemainingCredits != 49 {
					t.Fatalf("wrong billed receipt: %+v, %v", d, err)
				}
				publish++
				return nil
			}}})
			if err := e.proxy.SetSignEveryAction(tc.sign); err != nil {
				t.Fatal(err)
			}
			var lease *p2Backend
			if tc.journal {
				lease = newP2Backend()
				e.proxy.SetPendingStore(p2Store{lease})
			}
			wire := []byte(`{"method":"tools/call","id":1}`)
			refusal := errors.New("fixture write boundary")
			var forwardCtx context.Context
			e.proxy.SetUpstreamRouter(ownedFrameRouter{e.rr, func(ctx context.Context) (*Response, error) {
				forwardCtx = ctx
				provisional = PreparedEntryReceipt(ctx)
				if !PreparedEntryRequired(ctx) || PreparedDispatchRequired(ctx) || len(provisional) == 0 || e.remaining() != 49 || publish != 0 {
					t.Fatal("expected a hold and an unpublished ordinary allow before forwarding")
				}
				if lease != nil && len(lease.rows) != 0 {
					t.Fatal("unsent hold already settleable")
				}
				if err := FreezePreparedEntry(ctx, wire); err != nil {
					t.Fatal(err)
				}
				if tc.enter {
					if err := EnterPreparedDispatch(ctx, wire); err != nil {
						t.Fatal(err)
					}
					NoteDispatched(ctx)
				}
				if tc.cancel {
					cancel()
					if !tc.enter && EnterPreparedDispatch(ctx, wire) == nil {
						t.Fatal("cancelled call entered")
					}
				}
				return nil, refusal
			}})
			resp := e.call(7, "paid_read", `{}`)
			if resp.Error == nil || resp.Error.Code != CodeUpstreamError || resp.Error.Message != "upstream error: fixture write boundary" || (!tc.enter && len(resp.Error.Data) != 0) {
				t.Fatalf("router error changed: %+v", resp.Error)
			}
			wantOps, wantCredits, wantPublish, wantRows := []string{"hold", "release"}, int64(50), 0, 0
			if tc.enter {
				wantOps, wantCredits, wantPublish, wantRows = []string{"hold", "commit"}, 49, 1, 1
			}
			if !reflect.DeepEqual(budget.ops, wantOps) || e.remaining() != wantCredits || publish != wantPublish {
				t.Fatalf("operations=%v credits=%d publications=%d, want %v/%d/%d", budget.ops, e.remaining(), publish, wantOps, wantCredits, wantPublish)
			}
			if lease != nil && (len(lease.rows) != wantRows || len(lease.completed) != wantRows) {
				t.Fatalf("journal rows=%d completed=%d, want %d", len(lease.rows), len(lease.completed), wantRows)
			}
			if EnterPreparedDispatch(forwardCtx, wire) == nil || PreparedEntryReceipt(forwardCtx) != nil {
				t.Fatal("returned call can be reused")
			}
		})
	}
}
