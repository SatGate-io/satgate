package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"
)

// Adapt the round-2 lost-ack probe: Save can commit and then exhaust its
// deadline. Resolve and withdrawal independently honor their own contexts.
type entryOutcomeJournal struct {
	preparedEntryPinnedStore
	work       PendingWork
	claimed    bool
	onSave     func(context.Context, PendingWork) error
	onResolve  func(context.Context) error
	onWithdraw func(context.Context) error
}

func (j *entryOutcomeJournal) Save(c context.Context, w PendingWork) error {
	j.work = w
	return j.onSave(c, w)
}

func (j *entryOutcomeJournal) ResolveSave(c context.Context, w PendingWork) (bool, error) {
	if err := c.Err(); err != nil {
		return false, err
	}
	if err := j.onResolve(c); err != nil {
		return false, err
	}
	return j.p2Store.ResolveSave(c, w)
}

func (j *entryOutcomeJournal) WithdrawEntry(c context.Context, id string) (bool, error) {
	if c.Err() != nil || id != j.work.Record.ID || id == "" {
		return false, errors.New("withdrawal used the wrong deadline or work ID")
	}
	if err := j.onWithdraw(c); err != nil {
		return false, err
	}
	j.b.mu.Lock()
	defer j.b.mu.Unlock()
	if j.claimed {
		return false, nil
	}
	delete(j.b.rows, id)
	delete(j.b.locks, id)
	j.b.cancelled[id] = true
	return true, nil
}

func (j *entryOutcomeJournal) Process(c context.Context, id string, fn func(context.Context, PendingWork) (PendingDisposition, error)) (bool, error) {
	return j.p2Store.Process(c, id, func(c context.Context, w PendingWork) (PendingDisposition, error) {
		j.b.mu.Lock()
		j.claimed = true
		j.b.mu.Unlock()
		return fn(c, w)
	})
}

func TestPreparedEntryLostSaveOutcome(t *testing.T) {
	for _, tc := range []struct {
		name                                                 string
		stores, losesResolve, losesWithdrawal, recoveryFirst bool
		wantSend, wantDebit                                  bool
	}{
		{name: "stored", stores: true, wantSend: true, wantDebit: true},
		{name: "absent"},
		{name: "withdrawal-wins", stores: true, losesResolve: true},
		{name: "withdrawal-unavailable", stores: true, losesResolve: true, losesWithdrawal: true, wantDebit: true},
		{name: "recovery-wins", stores: true, losesResolve: true, recoveryFirst: true, wantDebit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEAEnv(t, eaOpts{})
			budget := preparedEntryBudget(e)
			if err := e.proxy.SetEveryActionSettings(EveryActionSettings{CommitTimeout: 80 * time.Millisecond, PendingRetry: time.Hour}); err != nil {
				t.Fatal(err)
			}
			backend := newP2Backend()
			j := &entryOutcomeJournal{preparedEntryPinnedStore: preparedEntryPinnedStore{p2Store{backend}, budget}}
			j.onSave = func(c context.Context, w PendingWork) error {
				if tc.stores {
					if err := j.preparedEntryPinnedStore.Save(c, w); err != nil {
						return err
					}
				}
				<-c.Done()
				return c.Err()
			}
			lost := errors.New("fixture lost response")
			var resolved, withdrew bool
			j.onResolve = func(c context.Context) error {
				resolved = true
				if _, ok := c.Deadline(); !ok {
					t.Error("resolve is unbounded")
				}
				if tc.losesResolve {
					<-c.Done()
					return c.Err()
				}
				return nil
			}
			j.onWithdraw = func(c context.Context) error {
				withdrew = true
				if len(budget.holds) != 1 || !reflect.DeepEqual(budget.ops, []string{"hold"}) {
					t.Error("the hold was not pinned when withdrawal started")
				}
				if tc.recoveryFirst {
					// Simulate a recovery claim followed by a callback failure.
					if _, err := j.Process(c, j.work.Record.ID, func(context.Context, PendingWork) (PendingDisposition, error) { return "", lost }); err != lost {
						t.Fatalf("recovery did not claim the row: %v", err)
					}
				}
				if tc.losesWithdrawal {
					return lost
				}
				return nil
			}
			e.proxy.SetPendingStore(j)
			var signed json.RawMessage
			var sends, publishes int
			recorder := func(env *eaEnv) ownedFrameRecorder {
				return ownedFrameRecorder{billingDecisionRecorder{env.base, func(raw json.RawMessage) error {
					var d MCPDecision
					if !bytes.Equal(raw, signed) || json.Unmarshal(raw, &d) != nil || d.DecisionReason != "budget_authorized" || d.CostCredits != 1 {
						t.Error("publication is not the stored billed allow")
					}
					publishes++
					if !reflect.DeepEqual(budget.ops, []string{"hold", "commit"}) {
						t.Errorf("billed allow published without a debit: %v", budget.ops)
					}
					return nil
				}}}
			}
			e.proxy.SetEvidenceRecorder(recorder(e))
			e.proxy.SetUpstreamRouter(ownedFrameRouter{e.rr, func(c context.Context) (*Response, error) {
				signed = PreparedEntryReceipt(c)
				if err := preparedEntryWrite(c); err != nil {
					return nil, ErrToolTableUnavailable
				}
				sends++
				return &Response{Result: json.RawMessage(`{}`)}, nil
			}})
			resp := e.call(7, "paid_read", `{}`)
			if tc.wantSend {
				if resp.Error != nil || sends != 1 {
					t.Errorf("stored work did not send: sends=%d error=%+v", sends, resp.Error)
				}
			} else if sends != 0 || resp.Error == nil || resp.Error.Code != -32002 || resp.Error.Message != "upstream error: tool names unavailable" || len(resp.Error.Data) != 0 {
				t.Errorf("unsent refusal changed: sends=%d error=%+v", sends, resp.Error)
			}
			if !resolved || withdrew != tc.losesResolve {
				t.Errorf("fresh resolve=%v withdrawal attempted=%v", resolved, withdrew)
			}
			if !tc.wantSend && tc.wantDebit && (len(budget.holds) != 1 || publishes != 0) {
				t.Errorf("unresolved refusal did not leave the pin for recovery: holds=%d publications=%d", len(budget.holds), publishes)
			}
			fresh := newEAEnv(t, eaOpts{})
			fresh.proxy.SetBudgetEnforcer(budget)
			fresh.proxy.SetEvidenceRecorder(recorder(fresh))
			fresh.proxy.SetPendingStore(j.p2Store)
			if err := fresh.proxy.SetSignEveryAction(true); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				fresh.proxy.FlushPending(t.Context())
			}
			if tc.wantDebit {
				if publishes != 1 || e.remaining() != 49 || !reflect.DeepEqual(budget.ops, []string{"hold", "commit"}) {
					t.Errorf("want one billed allow: publications=%d credits=%d ops=%v", publishes, e.remaining(), budget.ops)
				}
			} else {
				if publishes != 0 || e.remaining() != 50 || !reflect.DeepEqual(budget.ops, []string{"hold", "release"}) {
					t.Errorf("want released and unpublished: publications=%d credits=%d ops=%v", publishes, e.remaining(), budget.ops)
				}
				if err := j.p2Store.Save(t.Context(), j.work); !errors.Is(err, ErrPendingNotStored) {
					t.Errorf("late Save was not fenced: %v", err)
				}
			}
			if rows, err := j.List(t.Context()); len(rows) != 0 || err != nil || len(budget.holds) != 0 {
				t.Errorf("open rows=%d, holds=%d, error=%v", len(rows), len(budget.holds), err)
			}
		})
	}
}

func TestPreparedEntryDetachedWrite(t *testing.T) {
	for _, window := range []string{"during", "after"} {
		t.Run(window, func(t *testing.T) {
			e := newEAEnv(t, eaOpts{})
			var stopCaller context.CancelFunc
			e.ctx, stopCaller = context.WithCancel(t.Context())
			defer stopCaller()
			budget := preparedEntryBudget(e)
			j := &entryOutcomeJournal{preparedEntryPinnedStore: preparedEntryPinnedStore{p2Store{newP2Backend()}, budget}}
			j.onSave = func(c context.Context, w PendingWork) error {
				if window == "during" {
					stopCaller()
				}
				if err := c.Err(); err != nil {
					return err
				}
				return j.preparedEntryPinnedStore.Save(c, w)
			}
			e.proxy.SetPendingStore(j)
			var sends, publishes int
			e.proxy.SetEvidenceRecorder(ownedFrameRecorder{billingDecisionRecorder{e.base, func(json.RawMessage) error { publishes++; return nil }}})
			e.proxy.SetUpstreamRouter(ownedFrameRouter{e.rr, func(c context.Context) (*Response, error) {
				if err := preparedEntryWrite(c); err != nil {
					return nil, err
				}
				if window == "after" {
					stopCaller()
				}
				const limit = time.Second
				wc, stopWrite := PreparedEntryWriteContext(c, limit)
				defer stopWrite()
				// Like HTTP, this transport writes no bytes with a dead context.
				if err := wc.Err(); err != nil {
					return nil, err
				}
				if deadline, ok := wc.Deadline(); !ok || time.Until(deadline) > limit {
					t.Error("write did not retain a finite timeout")
				}
				sends++
				return &Response{Result: json.RawMessage(`{}`)}, nil
			}})
			resp := e.call(7, "paid_read", `{}`)
			if sends != 1 || publishes != 1 || e.remaining() != 49 || len(budget.holds) != 0 {
				t.Fatalf("caller cancellation: sends=%d publications=%d credits=%d holds=%d error=%+v", sends, publishes, e.remaining(), len(budget.holds), resp.Error)
			}
		})
	}
}
