package mcpserver

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/satgate-io/satgate/pkg/argrules"
)

// The public Proxy hands decisions to an injected recorder. This local
// recorder signs the receipt fields with a fresh Ed25519 key; it is not a
// hosted evidence implementation. Keep raw identities out of the receipt.
type recipientReceiptRecorder struct {
	key      ed25519.PrivateKey
	receipts []recipientSignedReceipt
}

type recipientSignedReceipt struct {
	payload   []byte
	signature []byte
	decision  MCPDecision
}

type recipientReceiptFields struct {
	Decision        string `json:"decision"`
	Reason          string `json:"decision_reason"`
	BudgetUnchecked bool   `json:"budget_not_evaluated"`
	Cost            int64  `json:"cost_credits"`
	Code            string `json:"denial_code"`
	Field           string `json:"argument_field"`
	RulesHash       string `json:"argument_rules_sha256"`
}

func (r *recipientReceiptRecorder) Preflight(ctx context.Context) error { return ctx.Err() }

func (r *recipientReceiptRecorder) RecordMCPDecision(ctx context.Context, d MCPDecision) (*MCPEvidence, error) {
	payload, err := json.Marshal(recipientReceiptFields{
		Decision: d.Decision, Reason: d.DecisionReason, BudgetUnchecked: d.BudgetNotEvaluated,
		Cost: d.CostCredits, Code: d.DenialCode, Field: d.ArgumentField, RulesHash: d.ArgumentRulesSHA256,
	})
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.receipts = append(r.receipts, recipientSignedReceipt{payload, ed25519.Sign(r.key, payload), d})
	hash := sha256.Sum256(payload)
	return &MCPEvidence{ReceiptID: fmt.Sprintf("recipient-refusal-%d", len(r.receipts)), ReceiptHash: hex.EncodeToString(hash[:])}, nil
}

func TestRecipientListProxy(t *testing.T) {
	const tool = "send-email"
	const recipient = `{"recipient_one_of":["ada@example.test","ops@example.test"]}`
	for _, tc := range []struct{ name, shapes, args, field string }{
		{"single", `{"to":` + recipient + `}`, `{"to":["ada@example.test","outside@example.test"]}`, "to"},
		{"absent-alternative", `{"cc":{"absent":true}},{"cc":` + recipient + `}`, `{"cc":"outside@example.test"}`, "cc"},
		{"two-fields-fail", `{"to":` + recipient + `,"cc":` + recipient + `}`, `{"to":"outside@example.test","cc":"outside@example.test"}`, "cc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proxy, upstream, _ := newArgProxy(t)
			pub, key, err := ed25519.GenerateKey(nil)
			if err != nil {
				t.Fatal(err)
			}
			rec := &recipientReceiptRecorder{key: key}
			proxy.SetEvidenceRecorder(rec)
			doc := `{"v":1,"rules":[{"tool":"` + tool + `","shapes":[` + tc.shapes + `]}]}`
			_, tok := argToken(t, tool, doc)
			info, err := proxy.auth.Verify(context.Background(), tok)
			if err != nil {
				t.Fatal("could not verify test capability")
			}
			if err := proxy.budget.Initialize(context.Background(), info.BudgetID, 50); err != nil {
				t.Fatal("could not initialize test budget")
			}
			handler := NewSSEServer(proxy, ":0").Handler()
			sid := mustInitSessionHandler(t, handler, tok)
			before := remainingFor2(t, proxy, tok)
			if before != 50 {
				t.Fatal("could not read starting budget")
			}
			request := json.RawMessage(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + tc.args + `}}`)
			status, _, body := streamablePostHandler(t, handler, "/mcp", sid, tok, request)
			if status != http.StatusOK || upstream.calls() != 0 {
				t.Fatal("recipient refusal did not stop before upstream dispatch")
			}
			if after := remainingFor2(t, proxy, tok); after != before {
				t.Fatalf("refused call changed budget from %d to %d", before, after)
			}
			var response Response
			if err := json.Unmarshal([]byte(body), &response); err != nil || response.Error == nil || response.Error.Code != CodePolicyDenied {
				t.Fatal("expected an argument policy error")
			}
			var data map[string]any
			if err := json.Unmarshal(response.Error.Data, &data); err != nil {
				t.Fatal("invalid error data")
			}
			want := "Every address in " + tc.field + " must be on the owner's list. Nothing was sent."
			if response.Error.Message != want || data["allowed"] != want || data["error"] != argrules.DenialCode || data["tool"] != tool || data["field"] != tc.field {
				t.Fatal("refusal text or metadata differs from design")
			}
			if len(rec.receipts) != 1 || data["receipt_id"] != "recipient-refusal-1" {
				t.Fatal("expected exactly one signed refusal")
			}
			receipt := rec.receipts[0]
			hash := sha256.Sum256(receipt.payload)
			if !ed25519.Verify(pub, receipt.payload, receipt.signature) || data["receipt_hash"] != hex.EncodeToString(hash[:]) {
				t.Fatal("invalid signature or receipt handle")
			}
			rules, err := argrules.ParseJSON([]byte(doc))
			if err != nil {
				t.Fatal(err)
			}
			canonical, err := argrules.Marshal(rules)
			if err != nil {
				t.Fatal(err)
			}
			wantRulesHash := sha256.Sum256([]byte("[" + string(canonical) + "]"))
			wantReceipt := recipientReceiptFields{
				Decision: "denied", Reason: "policy_denied", BudgetUnchecked: true,
				Code: argrules.DenialCode, Field: tc.field, RulesHash: hex.EncodeToString(wantRulesHash[:]),
			}
			var got recipientReceiptFields
			if err := json.Unmarshal(receipt.payload, &got); err != nil || got != wantReceipt {
				t.Fatal("signed refusal carries incorrect policy or budget fields")
			}
			// Check both sides of the evidence boundary, not just the projection.
			decision, err := json.Marshal(receipt.decision)
			if err != nil {
				t.Fatal(err)
			}
			for _, marker := range []string{"example.test", "recipient_one_of", "argrules:v1", "Nothing was sent."} {
				if bytes.Contains(receipt.payload, []byte(marker)) || bytes.Contains(decision, []byte(marker)) || (marker != "Nothing was sent." && strings.Contains(body, marker)) {
					t.Fatal("recipient data leaked across the refusal boundary")
				}
			}
		})
	}
}
