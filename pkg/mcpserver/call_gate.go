package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/satgate-io/satgate/pkg/argrules"
)

// CallGate is the one hook for checks that need state across calls (a
// spending limit over a day or week, a hold for the owner's approval). The
// proxy asks it about every tools/call, after the scope check and the token's
// argument rules and before cost, budget and the upstream call. A gate never
// sees a call that scope or argument rules already refused.
//
// A gate that admits a call may have taken something to do so (an amount
// reserved against a limit). It hands back Settle, and the proxy calls Settle
// exactly once with how the call ended, whatever happened after the gate:
// a later refusal, an upstream failure, or success.
type CallGate interface {
	// Admit decides about one call. It returns:
	//   (nil, nil)          the gate has no opinion; the call goes on.
	//   (admission, nil)    the call goes on (admission.Refusal == nil) or is
	//                       refused (admission.Refusal != nil).
	//   (nil, err)          the gate could not decide. The proxy refuses the
	//                       call: a control that cannot be checked is not skipped.
	Admit(ctx context.Context, call GateCall) (*GateAdmission, error)
}

// GateCall is what a gate may read about a call. Params is the exact params
// object that will be forwarded.
type GateCall struct {
	Token  *TokenInfo
	Tool   string
	Params json.RawMessage
	// RequestID is a stable name for this call: the same token, tool and
	// JSON-RPC id give the same value, so a retry with the same id is
	// recognisably the same call. Gates that need a narrower identity (for
	// example one per client session) mix their own in.
	RequestID string
	// Origin is what the router's tool-name table says Tool stands for (see
	// ToolOrigin). A gate that matches a shared budget reads the original name
	// from it when Tool is a renamed tool.
	Origin ToolOrigin
	// OrderCostPolicy is selected by the host, never by a request argument.
	OrderCostPolicy argrules.OrderCostPolicy
	// EventReserve is the host's bounded dollar exposure for EventReserveSchema.
	// The event reader still validates the original call, count and market.
	EventReserve       int64
	EventReserveSchema string
	// Now is the decision time. Gates read this, not the clock.
	Now time.Time
	// ReadOnly marks diagnostics and simulations. A holdings classifier may
	// inspect reservations but must not create or settle a reservation.
	ReadOnly bool
}

func (c GateCall) eventOrderCost(schema string) (argrules.EventOrderValue, argrules.OrderCostWhy) {
	v, why := argrules.EventOrderMaxCostOfCall(c.Params, c.Tool, schema)
	if why.Valued() && !v.Closing && schema == c.EventReserveSchema && c.EventReserve > v.Units {
		v.Units = c.EventReserve
	}
	return v, why
}

// GateAdmission is a gate's answer.
type GateAdmission struct {
	// Refusal, when set, stops the call before it is forwarded.
	Refusal *GateRefusal
	// Detail is signed into the allowed receipt when the call is forwarded.
	Detail GateReceiptDetail
	// Settle is called once with the outcome. It may be nil. It is called
	// for a refusal too (so a gate can undo what it took before refusing).
	Settle func(ctx context.Context, outcome GateOutcome)
}

// GateRefusal refuses a call with JSON-RPC -32001 and a signed receipt.
type GateRefusal struct {
	// Code is the stable code in the error data ("error") and in the
	// receipt ("denial_code").
	Code string
	// Message is a sentence for the agent. It must not carry a value the
	// agent sent.
	Message string
	// Data is merged into the error data next to "error", "tool" and the
	// evidence handles. It must not carry a value the agent sent.
	Data map[string]interface{}
	// Detail is signed into the refusal receipt. DenialCode defaults to Code.
	Detail GateReceiptDetail
	// SpendLimitID identifies a confirmed spend overage for local presentation.
	// It is never added to response data or receipt details.
	SpendLimitID string `json:"-"`
}

// GateReceiptDetail is what a gate adds to a signed receipt. Every field is
// text a gate chose (a rule's own field name, a limit, a window name, an id).
// None of them may hold a value the agent sent.
type GateReceiptDetail struct {
	DenialCode    string // refusals only
	ArgumentField string // the rule field concerned
	Window        string // "day" or "week"
	Limit         string // the owner's maximum, as written
	SpendUnit     string // known unit of Limit
	SpendCounts   string // policy field counted by Limit
	WindowTotal   string // total in the window after this call (allowed only)
	ApprovalID    string // the approval concerned
	// ClosingSellDollarBudgetExempt records that at least one otherwise
	// applicable dollar counter was skipped, not just that holdings qualified.
	ClosingSellDollarBudgetExempt bool

	// Shared, Symbol and Remaining are set only for a call that a limit with
	// a shared budget or a symbol cap counted or refused. Symbol is the
	// canonical symbol, Remaining the room left in the window after the
	// refusal (refusals only). None is an id or a name of the budget.
	Shared    bool
	Symbol    string
	Remaining string

	// Limits is every limit the call counted against, in the order checked.
	// Set on an allowed call only. A refusal does not carry it. Each entry
	// is text the gate chose; none is a budget id or name, an argument
	// value, this call's amount, or the room left.
	Limits []GateLimitReceipt
}

// GateLimitReceipt is one limit a call counted against.
type GateLimitReceipt struct {
	Unit        string `json:"unit,omitempty"`
	Counts      string `json:"counts,omitempty"`
	Window      string `json:"window,omitempty"`       // "day" or "week"
	Limit       string `json:"limit,omitempty"`        // the owner's maximum, as written
	WindowTotal string `json:"window_total,omitempty"` // that limit's total after this call
	Shared      bool   `json:"shared,omitempty"`       // true only for a shared-budget limit
}

// IsZero reports whether the detail adds nothing.
func (d GateReceiptDetail) IsZero() bool {
	return d.DenialCode == "" && d.ArgumentField == "" && d.Window == "" && d.Limit == "" &&
		d.WindowTotal == "" && d.ApprovalID == "" && !d.Shared && d.Symbol == "" && d.Remaining == "" &&
		len(d.Limits) == 0 && !d.ClosingSellDollarBudgetExempt
}

// GateOutcome says how an admitted call ended.
//
// A gate that took something to admit the call (an amount reserved against a
// limit) gives it back only when it knows the call did not run upstream: a
// zero GateOutcome (a refusal, a call stopped before it was sent, a call that
// was never sent, or an upstream JSON-RPC error that by the JSON-RPC 2.0
// specification means the request was not processed: -32700, -32600, -32601,
// -32602). When the call was sent and its fate is not known, Unknown is true
// and the gate must keep what it took. That is every other JSON-RPC error
// (-32603, -32000..-32099, any other code), a result with isError=true, and
// every failure after the send.
type GateOutcome struct {
	// Succeeded is true when the call reached the upstream and the upstream
	// accepted it: no JSON-RPC error, no isError result, no failure on the
	// way. It is false for a refusal and for every failure after the gate.
	Succeeded bool
	// Unknown is true when the call was sent to the upstream and nothing says
	// whether it ran: a timeout after the send, a connection reset or closed
	// after the send, a response that could not be read, an HTTP error status
	// with no JSON-RPC error, a context ended after the send, a redirect, a
	// JSON-RPC error other than -32700/-32600/-32601/-32602, a result with
	// isError=true. Succeeded is false then too. It is false for every
	// outcome SatGate knows.
	Unknown bool
}

// ValidatedCallRouter can attach a request-local lifetime to a validated
// tools/call, before stateful controls run. No callback is carried by the
// client or retained across calls, including approval retries.
type ValidatedCallRouter interface {
	BeginValidatedCall(context.Context, GateCall) (context.Context, func(context.Context, GateOutcome))
}

// SetCallGate installs g. Call it before the proxy serves requests. With no
// gate the proxy behaves as before.
func (p *Proxy) SetCallGate(g CallGate) { p.gate = g }

type gateDetailKey struct{}

// withGateDetail carries the admitted call's detail to recordMCPDecision.
func withGateDetail(ctx context.Context, d GateReceiptDetail) context.Context {
	if d.IsZero() {
		return ctx
	}
	return context.WithValue(ctx, gateDetailKey{}, d)
}

// ClosingSellDollarBudgetExempt reports the admission marker for a call in
// progress. Only the proxy can set it; a broker reply cannot assert it.
func ClosingSellDollarBudgetExempt(ctx context.Context) bool {
	d, _ := gateDetailFrom(ctx)
	return d.ClosingSellDollarBudgetExempt
}

func gateDetailFrom(ctx context.Context) (GateReceiptDetail, bool) {
	d, ok := ctx.Value(gateDetailKey{}).(GateReceiptDetail)
	return d, ok
}

// admitCall asks the gate about one call. It returns a refusal response when
// the call must not go on, or an admission to settle when it may.
func (p *Proxy) admitCall(ctx context.Context, req *Request, tokenInfo *TokenInfo, toolName string, origin func() ToolOrigin, policy argrules.OrderCostPolicy) (*GateAdmission, *Response) {
	if p.gate == nil {
		// The token carries a control and nothing here can enforce it.
		log.Error().Str("tool", toolName).Msg("token carries a control but no call gate is installed; refusing the call")
		return nil, p.controlsUnavailableResponse(ctx, req, tokenInfo, toolName)
	}
	if !gateEnforcesEventControls(p.gate) {
		// The token carries an event contract control and the installed
		// gate does not enforce them (no EventGate in the chain): refuse
		// rather than let the spending and approval gates pass it unchecked.
		if ctl, err := collectEventControls(tokenInfo, toolName); err != nil || ctl.any {
			log.Error().Str("tool", toolName).Msg("token carries an event contract control but no event gate is installed; refusing the call")
			return nil, p.controlsUnavailableResponse(ctx, req, tokenInfo, toolName)
		}
	}
	adm, err := p.gate.Admit(ctx, GateCall{
		Token:           tokenInfo,
		Tool:            toolName,
		Params:          req.Params,
		RequestID:       gateRequestID(tokenInfo, toolName, req),
		Origin:          origin(),
		OrderCostPolicy: policy,
		Now:             time.Now().UTC(),
	})
	if err != nil {
		log.Error().Err(err).Str("tool", toolName).Msg("call gate could not decide; refusing the call")
		return nil, p.controlsUnavailableResponse(ctx, req, tokenInfo, toolName)
	}
	if adm == nil {
		return nil, nil
	}
	if adm.Refusal != nil && adm.Refusal.validate() != nil {
		log.Error().Str("tool", toolName).Msg("call gate returned a refusal with no code or message; refusing the call")
		if adm.Settle != nil {
			adm.Settle(ctx, GateOutcome{})
		}
		return nil, p.controlsUnavailableResponse(ctx, req, tokenInfo, toolName)
	}
	if adm.Refusal != nil {
		resp := p.gateRefusalResponse(ctx, req, tokenInfo, toolName, adm.Refusal)
		if resp.Error != nil {
			resp.Error.SpendLimitID = adm.Refusal.SpendLimitID
		}
		if adm.Settle != nil {
			adm.Settle(ctx, GateOutcome{})
		}
		return nil, resp
	}
	return adm, nil
}

func (p *Proxy) controlsUnavailableResponse(ctx context.Context, req *Request, tokenInfo *TokenInfo, tool string) *Response {
	return p.refuseUnavailableCheck(ctx, tokenInfo, tool, unavailableControls,
		NewErrorResponseWithData(req.ID, CodeInternalError, "A limit on this token could not be checked, so the call was not sent", map[string]interface{}{
			"error": "tool_controls_unavailable",
			"tool":  tool,
		}))
}

// settle reports how the call ended. Only two endings are known not to have
// run: a call that was never sent, and a reply with a JSON-RPC error that by
// the JSON-RPC 2.0 specification means the request was not processed
// (-32700, -32600, -32601, -32602). Anything else that did not succeed is an
// unknown outcome (another JSON-RPC error, isError=true, a timeout, a closed
// connection, an unreadable reply, a redirect): the gate is told so and keeps
// what it took.
func (a *GateAdmission) settle(ctx context.Context, resp *Response, err error) {
	if a == nil || a.Settle == nil {
		return
	}
	rec := dispatchFrom(ctx)
	if rec == nil {
		// No record of the call's path (a caller that did not create one).
		// Nothing in the proxy takes this branch. Without a record nothing
		// shows the call was never sent, so only a protocol error that says
		// "not processed" gives the reservation back.
		switch {
		case err == nil && resp != nil && resp.Error != nil && rpcErrorMeansNotRun(resp.Error.Code):
			a.Settle(ctx, GateOutcome{})
		case err == nil && responseSucceeded(resp):
			a.Settle(ctx, GateOutcome{Succeeded: true})
		default:
			a.Settle(ctx, GateOutcome{Unknown: true})
		}
		return
	}
	a.Settle(ctx, recordedGateOutcome(rec))
}

func recordedGateOutcome(rec *dispatchRecord) GateOutcome {
	switch rec.classify() {
	case endRan:
		return GateOutcome{Succeeded: true}
	case endUnknown:
		return GateOutcome{Unknown: true}
	default:
		return GateOutcome{}
	}
}

func responseSucceeded(resp *Response) bool {
	if resp == nil || resp.Error != nil {
		return false
	}
	if len(resp.Result) == 0 {
		return true
	}
	var r struct {
		IsError json.RawMessage `json:"isError"`
	}
	if json.Unmarshal(resp.Result, &r) != nil {
		return true
	}
	return string(r.IsError) != "true"
}

// ChainGates asks each gate in order. The first refusal stops the chain and
// every gate that already admitted is settled as failed, so a reservation one
// gate took is given back when a later gate refuses. The call goes on only if
// every gate lets it. Order matters: put the gate that must run first (limits)
// before the one that may hold the call (approvals), so a call that would be
// refused is refused, not held.
func ChainGates(gates ...CallGate) CallGate {
	var live []CallGate
	for _, g := range gates {
		if g != nil {
			live = append(live, g)
		}
	}
	switch len(live) {
	case 0:
		return nil
	case 1:
		return live[0]
	}
	return chainGate(live)
}

type chainGate []CallGate

func (c chainGate) Admit(ctx context.Context, call GateCall) (*GateAdmission, error) {
	var admitted []*GateAdmission
	undo := func() {
		for i := len(admitted) - 1; i >= 0; i-- {
			if admitted[i].Settle != nil {
				admitted[i].Settle(ctx, GateOutcome{})
			}
		}
	}
	var detail GateReceiptDetail
	for _, g := range c {
		adm, err := g.Admit(ctx, call)
		if err != nil {
			undo()
			return nil, err
		}
		if adm == nil {
			continue
		}
		if adm.Refusal != nil {
			// Give back what earlier gates took. The refusing gate's own
			// Settle is passed on; the proxy calls it once.
			undo()
			return &GateAdmission{Refusal: adm.Refusal, Settle: adm.Settle}, nil
		}
		admitted = append(admitted, adm)
		detail = mergeGateDetail(detail, adm.Detail)
	}
	if len(admitted) == 0 {
		return nil, nil
	}
	return &GateAdmission{
		Detail: detail,
		Settle: func(ctx context.Context, o GateOutcome) {
			for i := len(admitted) - 1; i >= 0; i-- {
				if admitted[i].Settle != nil {
					admitted[i].Settle(ctx, o)
				}
			}
		},
	}, nil
}

// mergeGateDetail keeps what is set in either; a field set in both keeps the
// earlier gate's value.
func mergeGateDetail(a, b GateReceiptDetail) GateReceiptDetail {
	pick := func(x, y string) string {
		if x != "" {
			return x
		}
		return y
	}
	limits := a.Limits
	if len(limits) == 0 {
		limits = b.Limits
	}
	unit, counts := a.SpendUnit, a.SpendCounts
	if a.Limit == "" {
		unit, counts = b.SpendUnit, b.SpendCounts
	}
	return GateReceiptDetail{
		DenialCode:                    pick(a.DenialCode, b.DenialCode),
		ArgumentField:                 pick(a.ArgumentField, b.ArgumentField),
		Window:                        pick(a.Window, b.Window),
		Limit:                         pick(a.Limit, b.Limit),
		SpendUnit:                     unit,
		SpendCounts:                   counts,
		WindowTotal:                   pick(a.WindowTotal, b.WindowTotal),
		ApprovalID:                    pick(a.ApprovalID, b.ApprovalID),
		Shared:                        a.Shared || b.Shared,
		Symbol:                        pick(a.Symbol, b.Symbol),
		Remaining:                     pick(a.Remaining, b.Remaining),
		Limits:                        limits,
		ClosingSellDollarBudgetExempt: a.ClosingSellDollarBudgetExempt || b.ClosingSellDollarBudgetExempt,
	}
}

func (r *GateRefusal) validate() error {
	if r.Code == "" || r.Message == "" {
		return fmt.Errorf("a gate refusal needs a code and a message")
	}
	return nil
}

// gateRequestID names the call for a gate. A request with no JSON-RPC id (or
// a null one) has no name: it cannot be told apart from another such request,
// so it is never treated as a retry.
func gateRequestID(tokenInfo *TokenInfo, toolName string, req *Request) string {
	if id := strings.TrimSpace(string(req.ID)); id == "" || id == "null" {
		return ""
	}
	return generateRequestID(tokenInfo.BudgetID, toolName, req.ID)
}
