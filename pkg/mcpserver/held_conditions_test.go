package mcpserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/satgate-io/satgate/pkg/argrules"
)

func TestProxyHeldPlainConditions(t *testing.T) {
	_, tok := argToken(t, heldTool, heldRule)
	for _, simulated := range []bool{false, true} {
		name := "live"
		if simulated {
			name = "simulated"
		}
		t.Run(name, func(t *testing.T) {
			var ref MCPDecision
			for _, tc := range []struct {
				name, args string
				enabled    bool
				allowed    bool
			}{
				{"unset", `{}`, false, false},
				{"held", `{}`, true, true},
				{"listed-unset", `{"f":"x"}`, false, true},
				{"listed-held", `{"f":"x"}`, true, true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					p, simulation, _ := newArgProxy(t)
					calls := simulation.calls
					wantText := "ok"
					if !simulated {
						calls = useHeldHTTPUpstream(t, p)
						wantText = "Result from " + heldTool
					}
					if tc.enabled {
						pairs := []argrules.ToolField{{Tool: heldTool, Field: "f"}}
						p.SetHeldOneOf(pairs)
						pairs[0].Field = "not-f" // proxy owns its configuration
					}
					rec := &fakeEvidenceRecorder{}
					p.SetEvidenceRecorder(rec)
					var tokenRulesHash string
					p.SetCallGate(outageGateFunc(func(_ context.Context, c GateCall) (*GateAdmission, error) {
						tokenRulesHash = c.Token.ArgumentRulesSHA256()
						return nil, nil
					}))
					out := runCall(t, p, argCall(1, tok, heldTool, tc.args))
					if !tc.allowed {
						assertHeldDefaultRefusal(t, out, rec)
						if calls() != 0 || tokenRulesHash != "" {
							t.Fatal("refusal reached the call gate or upstream")
						}
						return
					}
					if out.denied || calls() != 1 {
						t.Fatal("call was not forwarded and allowed exactly once")
					}
					var result struct {
						Content []struct{ Text string }
					}
					if json.Unmarshal(out.resp.Result, &result) != nil || len(result.Content) != 1 || result.Content[0].Text != wantText {
						t.Fatal("allowed response did not carry the upstream result")
					}
					if tokenRulesHash != heldRuleHash() || len(rec.decisions) != 1 || rec.decisions[0].Decision != "allowed" {
						t.Fatal("missing allowed decision or signed rule document hash changed")
					}
					// All allowed calls use the same token and RPC ID in fresh proxies.
					// Compare the whole receipt-ready decision, without logging it.
					if tc.name == "listed-unset" {
						ref = rec.decisions[0]
					} else if tc.name == "listed-held" && !reflect.DeepEqual(rec.decisions[0], ref) {
						t.Fatal("enabling the option changed the allowed decision envelope")
					}
				})
			}
		})
	}
}

const (
	heldTool = "database_query"
	heldRule = `{"rules":[{"shapes":[{"f":{"one_of":["x"]}}],"tool":"database_query"}],"v":1}`
)

// The same fixture runs unchanged at the starting revision.
func TestProxyDefaultArgumentRuleReference(t *testing.T) {
	p, _, _ := newArgProxy(t)
	calls := useHeldHTTPUpstream(t, p)
	rec := &fakeEvidenceRecorder{}
	p.SetEvidenceRecorder(rec)
	_, tok := argToken(t, heldTool, heldRule)
	assertHeldDefaultRefusal(t, runCall(t, p, argCall(1, tok, heldTool, `{}`)), rec)
	if calls() != 0 {
		t.Fatal("refused call reached the upstream")
	}
}

func useHeldHTTPUpstream(t *testing.T, p *Proxy) func() int {
	t.Helper()
	u := newMockStreamableServer()
	t.Cleanup(u.server.Close)
	mgr := NewUpstreamManager(map[string]UpstreamConfig{"fixture": {Transport: "streamable", URL: u.server.URL + "/mcp", Timeout: time.Second}}, nil, "fixture", true)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); _ = mgr.Close() })
	if err := mgr.Start(ctx); err != nil {
		t.Fatal("could not start local fixture upstream")
	}
	p.upstream = mgr
	p.SetUpstreamRouter(&defaultRouter{mgr: mgr})
	return func() int {
		u.mu.Lock()
		defer u.mu.Unlock()
		calls := 0
		for _, method := range u.requests {
			if method == MethodToolsCall {
				calls++
			}
		}
		return calls
	}
}

func heldRuleHash() string {
	sum := sha256.Sum256([]byte("[" + heldRule + "]"))
	return hex.EncodeToString(sum[:])
}

func assertHeldDefaultRefusal(t *testing.T, out argOutcome, rec *fakeEvidenceRecorder) {
	t.Helper()
	const allowed = "f must be one of the 1 values this token allows"
	const message = `tool "database_query" argument "f": arguments are outside what this token allows: ` + allowed
	wantData := map[string]string{
		"error": "TOOL_ARGUMENT_DENIED", "tool": heldTool, "field": "f", "allowed": allowed,
		"receipt_id": "rcpt_test", "receipt_hash": "sha256:test", "evidence_pack_id": "ep_test",
		"evidence_url": "https://issuer.example/v1/evidence/evid_test",
		"verify_url":   "https://issuer.example/verify", "jwks_url": "https://issuer.example/.well-known/jwks.json",
	}
	if !out.denied || out.resp.Error.Code != CodePolicyDenied || out.resp.Error.Message != message {
		t.Fatal("default argument refusal changed")
	}
	var gotData map[string]string
	if json.Unmarshal(out.resp.Error.Data, &gotData) != nil || !reflect.DeepEqual(gotData, wantData) {
		t.Fatal("default error data or receipt handles changed")
	}
	if len(rec.decisions) != 1 {
		t.Fatal("expected one recorded refusal")
	}
	d := rec.decisions[0]
	if d.Decision != "denied" || d.DecisionReason != "policy_denied" || !d.BudgetNotEvaluated ||
		d.DenialCode != "TOOL_ARGUMENT_DENIED" || d.ArgumentField != "f" || d.ArgumentRulesSHA256 != heldRuleHash() {
		t.Fatal("default argument refusal receipt fields changed")
	}
}
