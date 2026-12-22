package mcpserver

import (
	"context"
	"errors"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/satgate-io/satgate/pkg/denial"
	"github.com/satgate-io/satgate/pkg/toolcontrols"
)

const (
	// DecisionHeld records a call stopped pending an owner's decision.
	DecisionHeld = "held"
	// DecisionReasonHeldForApproval is the receipt reason for DecisionHeld.
	DecisionReasonHeldForApproval = "held_for_approval"
)

// gateRefusalResponse refuses a call a gate stopped. It is the scope refusal's
// shape (CodePolicyDenied, a signed denied/policy_denied decision that read no
// balance), except a real approval hold signs held/held_for_approval. The error
// data holds the gate's own text and the evidence handles; it never holds a
// value the agent sent.
func (p *Proxy) gateRefusalResponse(ctx context.Context, req *Request, tokenInfo *TokenInfo, toolName string, r *GateRefusal) *Response {
	data := map[string]interface{}{}
	for k, v := range r.Data {
		data[k] = v
	}
	data["error"] = r.Code
	data["tool"] = toolName
	if p.evidence == nil && !p.signEveryAction {
		return NewErrorResponseWithData(req.ID, CodePolicyDenied, r.Message, data)
	}
	proofUnavailable := func(err error, stage string) *Response {
		log.Error().Err(err).Str("tool", toolName).Str("stage", stage).Msg("MCP gate denial evidence unavailable")
		return NewErrorResponseWithData(req.ID, CodeInternalError, "Evidence proof unavailable", map[string]interface{}{
			"error": "proof_unavailable",
			"tool":  toolName,
		})
	}
	if p.evidence == nil {
		return proofUnavailable(errNoRecorder, "no_recorder")
	}
	if err := p.evidence.Preflight(ctx); err != nil {
		return proofUnavailable(err, "preflight")
	}
	detail := r.Detail
	if detail.DenialCode == "" {
		detail.DenialCode = r.Code
	}
	recorder := gateDenialRecorder{proxy: p, req: req, tokenInfo: tokenInfo, detail: detail}
	var recorded any
	var err error
	if r.Code == toolcontrols.DenialCodeApprovalRequired && detail.DenialCode == r.Code && toolcontrols.ValidApprovalID(detail.ApprovalID) {
		recorded, err = recorder.record(ctx, toolName, DecisionHeld, DecisionReasonHeldForApproval)
	} else {
		recorded, err = denial.RecordSignedDenial(ctx, recorder, "policy_denied", tokenInfo.TokenID, toolName, time.Now().UTC())
	}
	if err != nil {
		return proofUnavailable(err, "record")
	}
	evidence, _ := recorded.(*MCPEvidence)
	if evidence == nil || evidence.ReceiptID == "" {
		return proofUnavailable(errors.New("recorder returned no receipt"), "record")
	}
	mergeEvidenceData(data, evidence)
	return NewErrorResponseWithData(req.ID, CodePolicyDenied, r.Message, data)
}

// gateDenialRecorder adapts the MCP evidence recorder to the shared denial
// helper for a gate refusal. It takes no lock.
type gateDenialRecorder struct {
	proxy     *Proxy
	req       *Request
	tokenInfo *TokenInfo
	detail    GateReceiptDetail
}

func (g gateDenialRecorder) RecordSignedDenial(ctx context.Context, in denial.SignedDenial) (any, error) {
	return g.record(ctx, in.Target, "denied", in.ReasonCode)
}

func (g gateDenialRecorder) record(ctx context.Context, tool, outcome, reason string) (any, error) {
	decision := MCPDecision{
		Decision:           outcome,
		DecisionReason:     reason,
		BudgetNotEvaluated: true,
		DenialCode:         g.detail.DenialCode,
		ArgumentField:      g.detail.ArgumentField,
		ControlWindow:      g.detail.Window,
		ControlLimit:       g.detail.Limit,
		ApprovalID:         g.detail.ApprovalID,
		ControlShared:      g.detail.Shared,
		ControlSymbol:      g.detail.Symbol,
	}
	if decision.ControlLimit != "" {
		decision.ControlSpendUnit, decision.ControlSpendCounts = g.detail.SpendUnit, g.detail.SpendCounts
	}
	evidence, err := g.proxy.recordMCPDecision(ctx, g.req, g.tokenInfo, tool, decision)
	if err != nil {
		return nil, err
	}
	return evidence, nil
}
