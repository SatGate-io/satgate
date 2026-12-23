package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// The versions a server settles: 1 for any work, 2 for entered dispatch only.
// Everything else is refused before the age limit, the publication and the
// debit, so the row stays open for a server that knows it.
func TestPreparedEntryVersionRule(t *testing.T) {
	const old = PendingHorizon + time.Hour
	for _, tc := range []struct {
		name    string
		kind    string
		version int
		entered bool
		age     time.Duration
		want    PendingDisposition // empty: refused with no effect
	}{
		{name: "ordinary-1", kind: "uncharged", version: 1, want: PendingCompleted},
		{name: "ordinary-1-old", kind: "uncharged", version: 1, age: old, want: PendingAgedOut},
		{name: "gap-1", kind: "gap", version: 1, want: PendingCompleted},
		{name: "entered-1", kind: "uncharged", version: 1, entered: true, want: PendingCompleted},
		{name: "entered-1-old", kind: "uncharged", version: 1, entered: true, age: old, want: PendingCompleted},
		{name: "entered-2", kind: "uncharged", version: 2, entered: true, want: PendingCompleted},
		{name: "entered-2-old", kind: "uncharged", version: 2, entered: true, age: old, want: PendingCompleted},
		{name: "ordinary-2", kind: "uncharged", version: 2},
		{name: "ordinary-2-old", kind: "uncharged", version: 2, age: old},
		{name: "gap-2", kind: "gap", version: 2},
		{name: "carve-2", kind: "carve", version: 2},
		{name: "entered-0", kind: "uncharged", version: 0, entered: true},
		{name: "entered-3", kind: "uncharged", version: 3, entered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newP2Backend()
			s := p2Store{b}
			w := p2Work(tc.kind)
			w.Version, w.EnteredDispatch = tc.version, tc.entered
			w.Record.Minute = w.Record.Minute.Add(-tc.age)
			if got := w.SupportedVersion(); got != (tc.want != "") {
				t.Errorf("SupportedVersion = %v", got)
			}
			if err := s.Save(t.Context(), w); err != nil {
				t.Fatal(err)
			}
			done, err := s.Process(t.Context(), w.Record.ID, p2Proxy(b).every().resolveDurable)
			effects := len(b.receipts) + len(b.gaps) + len(b.debit) + len(b.funded) + len(b.reconciled)
			if tc.want == "" {
				if done || err == nil || err.Error() != "unsupported pending version" || effects != 0 || len(b.completed) != 0 || b.parent != 100 {
					t.Fatalf("want a refusal with no effect: done=%v err=%v effects=%d completed=%v", done, err, effects, b.completed)
				}
				return
			}
			if !done || err != nil || b.completed[w.Record.ID] != tc.want || (effects == 0) != (tc.want == PendingAgedOut) {
				t.Fatalf("want %s: done=%v err=%v effects=%d completed=%v", tc.want, done, err, effects, b.completed)
			}
		})
	}
}

// versionJournal keeps the exact bytes of every Save and ResolveSave.
type versionJournal struct {
	preparedEntryPinnedStore
	saved, resolved [][]byte
	loseReply       bool
}

func (j *versionJournal) Save(c context.Context, w PendingWork) error {
	raw, err := json.Marshal(w)
	if err != nil {
		return err
	}
	j.saved = append(j.saved, raw)
	if err := j.preparedEntryPinnedStore.Save(c, w); err != nil {
		return err
	}
	if j.loseReply {
		return errors.New("fixture lost response")
	}
	return nil
}

func (j *versionJournal) ResolveSave(c context.Context, w PendingWork) (bool, error) {
	raw, err := json.Marshal(w)
	if err != nil {
		return false, err
	}
	j.resolved = append(j.resolved, raw)
	return j.preparedEntryPinnedStore.ResolveSave(c, w)
}

// ordinaryPayload is the stored form of ordinary work before entered dispatch
// had a version of its own: these keys, in this order, and no others.
type ordinaryPayload struct {
	Version    int
	Record     json.RawMessage
	Window     json.RawMessage `json:",omitempty"`
	Receipt    json.RawMessage `json:",omitempty"`
	BudgetData json.RawMessage `json:",omitempty"`
}

func requireOrdinaryPayload(t *testing.T, raw []byte) {
	t.Helper()
	var p ordinaryPayload
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&p); err != nil {
		t.Fatalf("ordinary payload has a new field: %v", err)
	}
	again, err := json.Marshal(p)
	if err != nil || p.Version != 1 || !bytes.Equal(again, raw) {
		t.Fatalf("ordinary payload changed: version=%d err=%v\n%s", p.Version, err, raw)
	}
}

func TestPreparedEntryVersionPayload(t *testing.T) {
	for _, tc := range []struct {
		name               string
		entered, loseReply bool
	}{
		{name: "entered", entered: true},
		{name: "entered-lost-reply", entered: true, loseReply: true},
		{name: "ordinary"},
		{name: "ordinary-lost-reply", loseReply: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEAEnv(t, eaOpts{})
			budget := preparedEntryBudget(e)
			published := 0
			e.proxy.SetEvidenceRecorder(ownedFrameRecorder{billingDecisionRecorder{e.base, func(json.RawMessage) error {
				published++
				return nil
			}}})
			j := &versionJournal{preparedEntryPinnedStore: preparedEntryPinnedStore{p2Store{newP2Backend()}, budget}, loseReply: tc.loseReply}
			e.proxy.SetPendingStore(j)
			if err := e.proxy.SetSignEveryAction(!tc.entered); err != nil {
				t.Fatal(err)
			}
			if tc.entered {
				e.proxy.SetUpstreamRouter(ownedFrameRouter{e.rr, func(ctx context.Context) (*Response, error) {
					if err := preparedEntryWrite(ctx); err != nil {
						return nil, err
					}
					return &Response{Result: json.RawMessage(`{}`)}, nil
				}})
			}
			if resp := e.call(7, "paid_read", `{}`); resp.Error != nil || published != 1 || e.remaining() != 49 {
				t.Fatalf("error=%+v publications=%d credits=%d", resp.Error, published, e.remaining())
			}
			if len(j.saved) != 1 || len(j.b.rows) != 1 || len(j.b.completed) != 1 {
				t.Fatalf("saves=%d rows=%d completed=%d", len(j.saved), len(j.b.rows), len(j.b.completed))
			}
			if tc.loseReply != (len(j.resolved) == 1) || (tc.loseReply && !bytes.Equal(j.resolved[0], j.saved[0])) {
				t.Errorf("ResolveSave did not compare the saved payload (%d resolves)", len(j.resolved))
			}
			for _, row := range j.b.rows {
				if !bytes.Equal(row, j.saved[0]) {
					t.Error("the stored row is not the saved payload")
				}
			}
			if !tc.entered {
				requireOrdinaryPayload(t, j.saved[0])
				return
			}
			var w PendingWork
			if err := json.Unmarshal(j.saved[0], &w); err != nil || w.Version != 2 || !w.EnteredDispatch {
				t.Errorf("entered payload: version=%d entered=%v err=%v", w.Version, w.EnteredDispatch, err)
			}
		})
	}
}

func TestPreparedEntryVersionGapPayload(t *testing.T) {
	for _, held := range []bool{false, true} {
		b := newP2Backend()
		ea := p2Proxy(b).every()
		w := p2Work("gap")
		ctx := t.Context()
		if held {
			var err error
			if ctx, _, err = ea.preparePending(ctx, w.Record); err != nil {
				t.Fatal(err)
			}
		}
		if err := ea.durableGap(ctx, nil, *w.Window); err != nil || len(b.rows) != 1 || len(b.gaps) != 1 {
			t.Fatalf("held=%v: err=%v rows=%d counted=%d", held, err, len(b.rows), len(b.gaps))
		}
		for _, row := range b.rows {
			requireOrdinaryPayload(t, row)
		}
	}
}

// The full encoding of ordinary work, byte for byte: rows written by any
// release compare equal (ResolveSave) with the same work written by this one.
func TestPreparedEntryVersionOrdinaryBytes(t *testing.T) {
	at := time.Date(2026, 12, 22, 10, 30, 0, 0, time.UTC)
	const want = `{"Version":1,"Record":{"ID":"a","Kind":"uncharged_commit","TenantID":"","TokenID":"","BudgetID":"","Method":"","Tool":"","Minute":"2026-12-22T10:30:00Z","Amount":1,"RequestID":"a","ChildBudgetID":"","Attempts":0,"Since":"2026-12-22T10:30:00Z"},"Receipt":{"r":1},"BudgetData":{"b":1}}`
	raw, err := json.Marshal(PendingWork{Version: 1, Record: PendingRecord{ID: "a", Kind: PendingUncharged, RequestID: "a", Amount: 1, Minute: at, Since: at}, Receipt: json.RawMessage(`{"r":1}`), BudgetData: json.RawMessage(`{"b":1}`)})
	if err != nil || string(raw) != want {
		t.Fatalf("ordinary work encodes differently: err=%v\n got %s\nwant %s", err, raw, want)
	}
}
