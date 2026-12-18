package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

type preparedFrameRecorder func(context.Context, []byte) error

func (r preparedFrameRecorder) BeforeRelease(ctx context.Context, frame []byte) error {
	return r(ctx, frame)
}

func TestPreparedDispatchAuthorizesOnlyTheFrozenFrame(t *testing.T) {
	for _, mode := range []string{"ack", "refusal", "mutated", "missing"} {
		t.Run(mode, func(t *testing.T) {
			const frozen = `{"jsonrpc":"2.0","id":7,"method":"tools/call"}`
			wire := []byte(frozen)
			stop := NewErrorResponse(json.RawMessage(`17`), CodePolicyDenied, "refused")
			stages := 0
			state := &preparedDispatch{run: func(stage func(context.Context, json.RawMessage) *GateRefusal) *Response {
				if stage(t.Context(), json.RawMessage(`{"signature":"prepared"}`)) != nil {
					return stop
				}
				return nil
			}}
			ctx := context.WithValue(t.Context(), preparedDispatchKey{}, state)
			var rec DispatchRecorder = preparedFrameRecorder(func(ctx context.Context, frame []byte) error {
				if mode == "mutated" {
					frame[0] = '['
				}
				return AdmitPreparedDispatch(ctx, frame, func(_ context.Context, raw json.RawMessage) *GateRefusal {
					stages++
					if string(raw) != `{"signature":"prepared"}` || string(frame) != frozen {
						t.Fatal("stage received different prepared values")
					}
					if mode == "refusal" {
						return &GateRefusal{Code: "stage_unavailable"}
					}
					return nil
				})
			})
			if mode == "missing" {
				rec = nil
			}
			err := CheckToolFrameRelease(ctx, wire, rec)
			if (err == nil) != (mode == "ack") || (state.refused == stop) != (mode == "refusal") || string(wire) != frozen {
				t.Fatalf("wrong release result: %v", err)
			}
			if wantStage := mode == "ack" || mode == "refusal"; (stages == 1) != wantStage {
				t.Fatalf("stage calls: %d", stages)
			}
			if mode == "ack" && !errors.Is(CheckToolFrameRelease(ctx, wire, rec), errPreparedDispatch) {
				t.Fatal("released the prepared frame twice")
			}
		})
	}
}
