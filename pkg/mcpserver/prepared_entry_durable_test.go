package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

func preparedEntryBudget(e *eaEnv) *ownedFrameBudget {
	b := &ownedFrameBudget{billingOperationBudget: &billingOperationBudget{InMemoryBudgetEnforcer: e.proxy.budget.(*InMemoryBudgetEnforcer)}}
	e.proxy.SetBudgetEnforcer(b)
	return b
}

func preparedEntryWrite(ctx context.Context) error {
	wire := []byte(`{"method":"tools/call","id":1}`)
	if err := FreezePreparedEntry(ctx, wire); err != nil {
		return err
	}
	return EnterPreparedDispatch(ctx, wire)
}

func TestPreparedEntryDurableSlowReply(t *testing.T) {
	e := newEAEnv(t, eaOpts{})
	budget := preparedEntryBudget(e)
	const ttl = 300 * time.Millisecond
	if err := e.proxy.SetEveryActionSettings(EveryActionSettings{HoldTTL: ttl, SignTimeout: 50 * time.Millisecond, CommitTimeout: 75 * time.Millisecond, PendingRetry: time.Hour}); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	prev := log.Logger
	log.Logger = zerolog.New(&logs)
	defer func() { log.Logger = prev }()
	var sent, published int
	var provisional json.RawMessage
	e.proxy.SetEvidenceRecorder(ownedFrameRecorder{billingDecisionRecorder{e.base, func(raw json.RawMessage) error {
		if !bytes.Equal(raw, provisional) {
			t.Fatal("allow differs from the provisional receipt")
		}
		published++
		return nil
	}}})
	e.proxy.SetUpstreamRouter(ownedFrameRouter{e.rr, func(ctx context.Context) (*Response, error) {
		provisional = PreparedEntryReceipt(ctx)
		if err := preparedEntryWrite(ctx); err != nil {
			return nil, err
		}
		sent++
		time.Sleep(500 * time.Millisecond)
		return &Response{Result: json.RawMessage(`{}`)}, nil
	}})
	resp := e.call(7, "paid_read", `{}`)
	if credits := e.remaining(); resp.Error != nil || sent != 1 || published != 1 || credits != 49 || strings.Contains(logs.String(), "could not commit") {
		t.Fatalf("error=%+v sends=%d publications=%d credits=%d ops=%v logs=%s", resp.Error, sent, published, credits, budget.ops, logs.String())
	}
}

type preparedEntrySaveFault struct {
	p2Store
	mode string
}

func (s preparedEntrySaveFault) Save(ctx context.Context, _ PendingWork) error {
	if s.mode == "timeout" {
		<-ctx.Done()
		return ctx.Err()
	}
	return ErrPendingNotStored
}

func TestPreparedEntryDurableFailureRefusesWrite(t *testing.T) {
	for _, mode := range []string{"save", "timeout", "publish"} {
		t.Run(mode, func(t *testing.T) {
			e := newEAEnv(t, eaOpts{})
			budget := preparedEntryBudget(e)
			if err := e.proxy.SetEveryActionSettings(EveryActionSettings{CommitTimeout: 50 * time.Millisecond, PendingRetry: time.Hour}); err != nil {
				t.Fatal(err)
			}
			journal := p2Store{newP2Backend()}
			if mode != "publish" {
				e.proxy.SetPendingStore(preparedEntrySaveFault{journal, mode})
			}
			var sent, published int
			e.proxy.SetEvidenceRecorder(ownedFrameRecorder{billingDecisionRecorder{e.base, func(json.RawMessage) error {
				if mode == "publish" {
					return errors.New("fixture: publication refused")
				}
				published++
				return nil
			}}})
			e.proxy.SetUpstreamRouter(ownedFrameRouter{e.rr, func(ctx context.Context) (*Response, error) {
				if err := preparedEntryWrite(ctx); err != nil {
					return nil, ErrToolTableUnavailable
				}
				sent++
				return &Response{Result: json.RawMessage(`{}`)}, nil
			}})
			resp := e.call(7, "paid_read", `{}`)
			if sent != 0 || published != 0 || e.remaining() != 50 || len(budget.holds) != 0 || !reflect.DeepEqual(budget.ops, []string{"hold", "release"}) ||
				resp.Error == nil || resp.Error.Code != CodeUpstreamError || resp.Error.Message != "upstream error: tool names unavailable" || len(resp.Error.Data) != 0 {
				t.Fatalf("error=%+v sends=%d publications=%d credits=%d open holds=%d ops=%v", resp.Error, sent, published, e.remaining(), len(budget.holds), budget.ops)
			}
		})
	}
}

// The journal fixture models the production Save contract: publishable work
// and the exact pin become durable together from the perspective of recovery.
// The enterprise tests exercise the actual Postgres/Redis implementation.
type preparedEntryPinnedStore struct {
	p2Store
	budget *ownedFrameBudget
}

func (s preparedEntryPinnedStore) Save(ctx context.Context, w PendingWork) error {
	if err := s.p2Store.Save(ctx, w); err != nil {
		return err
	}
	h := s.budget.holds[debitKey(w.Record.BudgetID, w.Record.RequestID)]
	if h == nil {
		return errors.New("fixture: cannot pin absent hold")
	}
	h.expires = h.expires.Add(time.Hour)
	return nil
}

func TestPreparedEntryDurableRestart(t *testing.T) {
	e := newEAEnv(t, eaOpts{})
	budget := preparedEntryBudget(e)
	now := time.Now()
	budget.now = func() time.Time { return now }
	backend := newP2Backend()
	journal := preparedEntryPinnedStore{p2Store{backend}, budget}
	e.proxy.SetPendingStore(journal)
	var provisional json.RawMessage
	var sent, published int
	recorder := func(forProxy *eaEnv) ownedFrameRecorder {
		return ownedFrameRecorder{billingDecisionRecorder{forProxy.base, func(raw json.RawMessage) error {
			var d MCPDecision
			if !bytes.Equal(raw, provisional) || json.Unmarshal(raw, &d) != nil || d.DecisionReason != "budget_authorized" || d.CostCredits != 1 || d.RemainingCredits != 49 {
				t.Fatal("recovery did not publish the exact billed allow")
			}
			published++
			return nil
		}}}
	}
	e.proxy.SetEvidenceRecorder(recorder(e))
	fresh := newEAEnv(t, eaOpts{})
	fresh.proxy.SetEvidenceRecorder(recorder(fresh))
	fresh.proxy.SetBudgetEnforcer(budget)
	fresh.proxy.SetPendingStore(p2Store{backend})
	if err := fresh.proxy.SetSignEveryAction(true); err != nil {
		t.Fatal(err)
	}
	e.proxy.SetUpstreamRouter(ownedFrameRouter{e.rr, func(ctx context.Context) (*Response, error) {
		provisional = PreparedEntryReceipt(ctx)
		if err := preparedEntryWrite(ctx); err != nil {
			return nil, err
		}
		sent++
		// No finish and no in-flight state is available to the new proxy.
		now = now.Add(2 * e.proxy.EveryActionSettings().HoldTTL)
		for range 2 {
			fresh.proxy.FlushPending(t.Context())
		}
		if credits := fresh.remaining(); sent != 1 || published != 1 || credits != 49 || !reflect.DeepEqual(budget.ops, []string{"hold", "commit"}) {
			t.Errorf("before original finish: sends=%d publications=%d credits=%d ops=%v", sent, published, credits, budget.ops)
		}
		return &Response{Result: json.RawMessage(`{}`)}, nil
	}})
	if resp := e.call(7, "paid_read", `{}`); resp.Error != nil || published != 1 || e.remaining() != 49 || len(budget.holds) != 0 {
		t.Fatalf("original return repeated or lost recovery: error=%+v publications=%d credits=%d holds=%d", resp.Error, published, e.remaining(), len(budget.holds))
	}
}
