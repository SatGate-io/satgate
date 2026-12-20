package mcpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"time"

	"github.com/rs/zerolog/log"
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
	receipt json.RawMessage
	wire    []byte
	enterBy time.Time
	entered bool
	closed  bool
	finish  func(entered bool) bool // reports whether receipt handles may be delivered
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

// EnterPreparedDispatch marks the single possible write of the frozen frame.
// Call it after the last local guard, immediately before the first possible
// write. It does no I/O. After success, do not retry or change the frame, even
// if the write fails. The proxy finishes billing when the router returns.
func EnterPreparedDispatch(ctx context.Context, wire []byte) error {
	state := preparedEntryFrom(ctx)
	if state == nil || state.closed || state.entered || state.wire == nil || !bytes.Equal(wire, state.wire) ||
		ctx.Err() != nil || (!state.enterBy.IsZero() && !time.Now().Before(state.enterBy)) {
		return errPreparedDispatch
	}
	state.entered = true
	return nil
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

func (p *Proxy) publishEnteredDecision(ctx context.Context, prep *pendingPreparation) bool {
	if err := p.publishPreparedDispatch(context.WithoutCancel(ctx), prep); err != nil {
		log.Error().Err(err).Msg("entered dispatch could not publish its decision")
		return false
	}
	return true
}

// Save and process the same durable work as ordinary held calls. Do not use
// ResolveSave here: it can tombstone a missing row, but entry cannot be undone.
func (ea *everyAction) storeEnteredDispatch(ctx context.Context, w PendingWork) (bool, error) {
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), ea.cfg().CommitTimeout)
	defer cancel()
	if err := ea.durable.Save(c, w); err != nil {
		return false, err
	}
	_, err := ea.durable.Process(c, w.Record.ID, ea.resolveDurable)
	return true, err
}

// Retry the same immutable work in the slot reserved before taking the hold.
// known skips ResolveSave; no request context or release callback is kept.
func (ea *everyAction) keepEnteredDispatch(slot *pendingSlot, prep *pendingPreparation) {
	w := prep.work
	u := &unknownOutcome{known: true}
	u.absent = func(ctx context.Context, _ PendingRecord) error {
		stored, err := ea.storeEnteredDispatch(ctx, w)
		if stored {
			return nil // the durable store owns any remaining effect retries
		}
		return err
	}
	ea.keepUnknown(slot, w.Record, u)
}
