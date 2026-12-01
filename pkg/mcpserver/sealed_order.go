package mcpserver

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/satgate-io/satgate/pkg/argrules"
)

// CheckedOrder is the private projection of a placement as seen by the spend
// gate. Do not put it in a decision, event or public receipt.
type CheckedOrder struct {
	Tool     string
	Original string
	Service  string
	fields   map[string]json.RawMessage
}

// Fields returns a copy of the fixed projection. Nil raw messages encode as
// explicit JSON nulls. The returned values must only be used privately.
func (o CheckedOrder) Fields() map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(o.fields))
	for k, v := range o.fields {
		out[k] = append(json.RawMessage(nil), v...)
	}
	return out
}

// CheckedOrderFromContext is available to the receipt recorder on an allowed
// path; it is not serialized with the gate's receipt detail.
func CheckedOrderFromContext(ctx context.Context) (CheckedOrder, bool) {
	d, _ := gateDetailFrom(ctx)
	if d.checkedOrder == nil {
		return CheckedOrder{}, false
	}
	return *d.checkedOrder, true
}

func checkedOrder(call GateCall, own string, args map[string]json.RawMessage) *CheckedOrder {
	var account string
	switch strings.ToLower(own) {
	case "place_crypto_order":
		account = "rhs_account_number"
	case "place_equity_order":
		account = "account_number"
	default:
		return nil
	}
	if args == nil {
		return nil
	}
	return &CheckedOrder{Tool: call.Tool, Original: own, Service: call.Origin.Service, fields: map[string]json.RawMessage{
		"account": args[account], "symbol": args["symbol"], "side": args["side"], "type": args["type"],
		"dollar_amount": args["dollar_amount"], "quantity": args["quantity"], "limit_price": args["limit_price"], "stop_price": args["stop_price"],
	}}
}

func orderDetail(call GateCall, own string) *GateAdmission {
	if !argrules.IsOrderTool(own) {
		return nil
	}
	args, why := argrules.OrderCallArguments(call.Params, call.Tool)
	if why != argrules.NumericFieldOK {
		return nil
	}
	order := checkedOrder(call, own, args)
	if order == nil {
		return nil
	}
	return &GateAdmission{Detail: GateReceiptDetail{checkedOrder: order}}
}
