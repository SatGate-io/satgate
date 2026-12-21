package mcpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"time"
)

// PreparedDispatchRouter opts a signed tool call into pre-charge dispatch
// admission. It must pin the same route it will forward on. A selected route
// must call AdmitPreparedDispatch synchronously with its frozen upstream
// frame, honor its error, and send that same frame at most once.
type PreparedDispatchRouter interface {
	RequiresPreparedDispatch(ctx context.Context, tenantID, tool string) bool
}

// PreparedEntryRouter opts a pinned route into a hold that is only settled
// once its own write boundary is entered. Unlike PreparedDispatchRouter, it
// does not turn a router's refusal into a policy denial. The router must use
// the handshake synchronously on the forwarding goroutine and must not write
// until EnterPreparedDispatch succeeds.
type PreparedEntryRouter interface {
	RequiresPreparedEntry(ctx context.Context, tenantID, tool string) bool
}

type preparedEntryKey struct{}

type preparedEntry struct {
	receipt       json.RawMessage
	wire          []byte
	enterBy       time.Time
	commitTimeout time.Duration
	entered       bool
	closed        bool
	enter         func(context.Context) error
	withdraw      func(context.Context) bool
	release       func()
	complete      func() bool // reports whether receipt handles may be delivered
}

func preparedEntryFrom(ctx context.Context) *preparedEntry {
	state, _ := ctx.Value(preparedEntryKey{}).(*preparedEntry)
	return state
}

// PreparedEntryRequired reports whether the proxy selected the owned boundary.
func PreparedEntryRequired(ctx context.Context) bool { return preparedEntryFrom(ctx) != nil }

// PreparedEntryReceipt returns a private copy of the provisional signed allow
// for route preparation (e.g. to name it in a reservation). It is not a
// published receipt and must not be delivered to the caller by the router.
func PreparedEntryReceipt(ctx context.Context) json.RawMessage {
	if state := preparedEntryFrom(ctx); state != nil && !state.closed && !state.entered {
		return bytes.Clone(state.receipt)
	}
	return nil
}

// FreezePreparedEntry freezes the final prepared tools/call frame, after
// route-specific rewriting but before the router's last local guards.
func FreezePreparedEntry(ctx context.Context, wire []byte) error {
	state := preparedEntryFrom(ctx)
	if state == nil || state.closed || state.wire != nil || len(state.receipt) == 0 || len(wire) == 0 {
		return errPreparedDispatch
	}
	state.wire = bytes.Clone(wire)
	return nil
}

// EnterPreparedDispatch makes the signed allow and any charge durable before
// authorizing the single possible write of the frozen frame. Call it after
// the last local guard, immediately before the write. After success, do not
// retry or change the frame, even if the write fails.
func EnterPreparedDispatch(ctx context.Context, wire []byte) error {
	state := preparedEntryFrom(ctx)
	if state == nil || state.closed || state.entered || state.enter == nil || state.wire == nil || !bytes.Equal(wire, state.wire) ||
		ctx.Err() != nil || (!state.enterBy.IsZero() && !time.Now().Before(state.enterBy)) {
		return errPreparedDispatch
	}
	release := state.release
	if state.withdraw != nil {
		// From the moment Save starts, finish must not release on an unwind:
		// only this entry attempt can prove absence or withdraw its work.
		state.release = nil
	}
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), state.commitTimeout)
	defer cancel()
	err := state.enter(c)
	cancel()
	if err != nil {
		state.closed = true // no second attempt, even with the same bytes
		// Unless Save proved absence, only a committed withdrawal authorizes
		// release. On a lost reply or a recovery claim, leave the pin for
		// journal recovery or pin cleanup, not the forwarding goroutine.
		if state.withdraw != nil && !errors.Is(err, ErrPendingNotStored) && !state.withdraw(ctx) {
			release = nil
		}
		if release != nil {
			release()
			state.release = nil
		}
		return errPreparedDispatch
	}
	state.entered = true
	state.release = nil // a successful entry is never unwound
	return nil
}

// PreparedEntryWriteContext gives an entered call a bounded write that does
// not inherit the caller's cancellation. Use it only for writing the exact
// frozen frame after EnterPreparedDispatch succeeds, not for pre-entry guards.
func PreparedEntryWriteContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if state := preparedEntryFrom(ctx); state != nil && state.entered && !state.closed {
		return context.WithTimeout(context.WithoutCancel(ctx), timeout)
	}
	return ctx, func() {}
}

func (state *preparedEntry) finish() bool {
	state.closed = true
	state.receipt, state.wire, state.enter, state.withdraw = nil, nil, nil, nil
	release, complete := state.release, state.complete
	state.release, state.complete = nil, nil
	if !state.entered {
		if release != nil {
			release()
		}
		return false
	}
	return complete == nil || complete()
}

type preparedDispatchKey struct{}

type preparedDispatch struct {
	run      func(func(context.Context, json.RawMessage) *GateRefusal) *Response
	entered  bool
	checking bool
	wireHash [sha256.Size]byte
	allowed  bool
	released bool
	refused  *Response
}

var errPreparedDispatch = errors.New("prepared dispatch did not authorize release")

// PreparedDispatchRequired reports whether the proxy selected the handshake.
func PreparedDispatchRequired(ctx context.Context) bool {
	state, _ := ctx.Value(preparedDispatchKey{}).(*preparedDispatch)
	return state != nil
}

// AdmitPreparedDispatch lets the proxy prepare, but not publish, an allow
// receipt. The stage callback associates the exact frozen frame with the
// exact signed receipt bytes (read only). Only after the stage acknowledges
// success can the proxy publish the allow or authorize money. A stage refusal
// is returned to the agent by the proxy, not via the transport error.
// This is for selected calls only, on the forwarding goroutine.
func AdmitPreparedDispatch(ctx context.Context, wire []byte, stage func(context.Context, json.RawMessage) *GateRefusal) error {
	state, _ := ctx.Value(preparedDispatchKey{}).(*preparedDispatch)
	if state == nil || !state.checking || state.entered || stage == nil || sha256.Sum256(wire) != state.wireHash {
		return errPreparedDispatch
	}
	state.entered = true
	state.refused = state.run(stage)
	state.allowed = state.refused == nil
	if !state.allowed {
		return errPreparedDispatch
	}
	return nil
}

// CheckToolFrameRelease runs the recorder on a copy of the final frame. For
// a selected route it also consumes the one authorization for that frame.
// A writer must call it before writing a tools/call frame, even with no recorder.
func CheckToolFrameRelease(ctx context.Context, wire []byte, recorder DispatchRecorder) error {
	state, _ := ctx.Value(preparedDispatchKey{}).(*preparedDispatch)
	if state != nil {
		if state.checking || state.entered || state.released || recorder == nil {
			return errPreparedDispatch
		}
		state.checking = true
		state.wireHash = sha256.Sum256(wire)
		defer func() { state.checking = false }()
	}
	if recorder != nil {
		if err := recorder.BeforeRelease(ctx, bytes.Clone(wire)); err != nil {
			return err
		}
	}
	if state != nil {
		if !state.allowed {
			return errPreparedDispatch
		}
		state.released = true
	}
	return nil
}

type preparedDispatchSpendKey struct{}

// PreparedDispatchSpendID returns the legacy Spend request identity when an
// opted-in priced call uses a reversible hold instead. The hold ID still names
// only this attempt; a budget adapter can retain its existing Spend dedupe key.
func PreparedDispatchSpendID(ctx context.Context) string {
	id, _ := ctx.Value(preparedDispatchSpendKey{}).(string)
	return id
}

func (p *Proxy) publishPreparedDispatch(ctx context.Context, prep *pendingPreparation) error {
	if prep == nil || len(prep.work.Receipt) == 0 {
		return errNoReceipt
	}
	recorder, ok := p.evidence.(PendingEvidenceRecorder)
	if !ok {
		return errNoRecorder
	}
	ctx, cancel := context.WithTimeout(ctx, p.every().cfg().SignTimeout)
	defer cancel()
	return recorder.PublishPendingDecision(ctx, prep.work.Receipt)
}

// Complete only work already durably queued by entry. If effects fail, the
// open row is still owned by the journal and recoverable after a restart.
func (ea *everyAction) completeEnteredDispatch(ctx context.Context, id string) error {
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), ea.cfg().CommitTimeout)
	defer cancel()
	_, err := ea.durable.Process(c, id, ea.resolveDurable)
	return err
}
