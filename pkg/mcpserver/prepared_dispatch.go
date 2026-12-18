package mcpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
)

// PreparedDispatchRouter opts a signed tool call into pre-charge dispatch
// admission. It must pin the same route it will forward on. A selected route
// must call AdmitPreparedDispatch synchronously with its frozen upstream
// frame, honor its error, and send that same frame at most once.
type PreparedDispatchRouter interface {
	RequiresPreparedDispatch(ctx context.Context, tenantID, tool string) bool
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
