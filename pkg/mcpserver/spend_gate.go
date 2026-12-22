package mcpserver

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/satgate-io/satgate/pkg/argrules"
	"github.com/satgate-io/satgate/pkg/toolcontrols"
)

// DenialDuplicateRequest is the code for a call that repeats a request id the
// gate already admitted, with the same params, in the same window. Forwarding
// it again would send a second order that the limit counts once.
const DenialDuplicateRequest = "DUPLICATE_REQUEST"

// counterGrace keeps a counter a little past the end of its window, so a
// settle that runs just after the boundary still finds it.
const counterGrace = time.Hour

// SpendGate is the CallGate that enforces a token's spending limits
// (toolcontrols.SpendLimit) against a durable SpendStore.
//
// For each limit that covers the call it reads the limit's field as an exact
// decimal and reserves it in the store before the call is forwarded. If the
// total would pass the owner's maximum, the call is refused.
//
// When the call ends, the reservation is given back only when SatGate knows
// the call did not run upstream:
//
//   - it was never sent (a dial or connect failure before any byte of the
//     request was written, a request that could not be built, a refusal by
//     a later gate, a session closed before dispatch), or
//   - the upstream answered with a JSON-RPC protocol error that by the
//     JSON-RPC 2.0 specification means the request was not processed:
//     -32700 (parse error), -32600 (invalid request), -32601 (method not
//     found), -32602 (invalid params).
//
// It is kept for everything else: the amount stays counted when the upstream
// accepted the call, and also when the call was sent and SatGate cannot tell
// whether it ran: any other JSON-RPC error (-32603 Internal error,
// -32000..-32099, any other code), a result with isError=true (a tool can
// fail after a partial or full execution), a timeout after the send, a
// connection reset or closed after the send, an unreadable or partial reply,
// a context ended after dispatch, an HTTP error status with no JSON-RPC body,
// a redirect of the call. An order that may have been placed must stay
// counted, or the agent could spend past the owner's maximum. Those are
// logged as "outcome unknown; reservation kept".
//
// Known effect, accepted: an order the broker itself rejects (insufficient
// funds, market closed) still counts toward the day's total.
//
// A limit that carries value "event_max_cost" counts each event contract
// order at the most it can cost under the limit's value schema
// (argrules.EventOrderMaxCost), the number every event control uses. An order
// that can only close a position is not counted.
//
// A limit that carries value "order_max_cost" (toolcontrols.SpendLimit.Value)
// does not read its field. It counts each call at the most it can cost,
// argrules.OrderMaxCost: dollar_amount, or quantity times limit_price for a
// day limit order of shares. The call is valued once and that one number is
// reserved against every value limit the call meets (the token's day and
// week limits, a shared budget's total and its symbol caps, a token's symbol
// cap). A call that cannot be valued is refused for one fixed reason. An
// order that does not fill still counts until the window resets: the
// reservation and its give-back rules above are the same.
type SpendGate struct {
	store toolcontrols.SpendStore

	// CallScope, when set, narrows what "the same call" means (for example
	// to one client session). Two calls with the same request id and params
	// but a different scope are different calls.
	CallScope func(ctx context.Context) string

	// SharedBudgetValidator confirms, for every sealed shared-budget reference
	// on a call, that the owner's saved budget still stands and says what the
	// token's word says. It runs before any counter is read or changed. With no
	// validator configured a call that covers a shared-budget reference is
	// refused (see SharedBudgetValidator).
	SharedBudgetValidator SharedBudgetValidator

	// BudgetGoverns reports whether a shared budget can govern an order tool
	// by its own name (the enterprise wires mcpbudget.CanGovern). nil means
	// the two order tools the gate knows (toolcontrols.SymbolCapTool).
	BudgetGoverns func(tool string) bool

	// ReceiptOrder classifies an order by its resolved tool name for receipt
	// annotations only. When nil, use the built-in order-cost tools and
	// orders identified by a successfully reserved event-cost limit.
	ReceiptOrder func(tool string) bool

	// DollarBudgetExempt is an opt-in trusted classifier. It must authenticate
	// Robinhood route provenance (not a service label or tool prefix) and prove
	// the parsed size closes a position without opening/increasing a short,
	// accounting for concurrent and reserved sells. The public package never
	// reads holdings. Wire the same classifier for real calls and checks.
	// Only a resolved, listed origin matching RobinhoodSellDollarBudgetRule
	// reaches it. Nil, false or an error preserves ordinary budget accounting.
	// It skips only unscoped dollar windows, never other gates or credits.
	DollarBudgetExempt func(ctx context.Context, call GateCall, order toolcontrols.DollarBudgetOrder) (bool, error)

	// DollarBudgetCountedFraction is the trusted partial-close classifier. A
	// non-nil fraction between zero and one is the part of the order that
	// still counts against unscoped dollar windows. Nil, invalid or error
	// counts the whole order. When set, this supersedes DollarBudgetExempt.
	DollarBudgetCountedFraction func(context.Context, GateCall, toolcontrols.DollarBudgetOrder) (*big.Rat, error)
	// PrepareClosingSellCounters authorizes a discount only after the host
	// has validated the original counter destinations for correction.
	PrepareClosingSellCounters func(context.Context, GateCall, []ClosingSellCounter) bool
	// ClosingSellBroker confirms that the listed service is the Robinhood
	// connector even when its configured name is not "robinhood".
	ClosingSellBroker func(context.Context, GateCall) bool

	// now is the clock; nil means time.Now. Tests set it.
	now func() time.Time
}

// ErrSharedBudgetUnavailable is what a SharedBudgetValidator returns when the
// budget a sealed reference names is not one the token's tenant has right now:
// no such budget, archived, or limits that differ from the saved ones.
var ErrSharedBudgetUnavailable = errors.New("shared budget unavailable")

// SharedBudgetValidator checks everything a token carries for one shared
// budget against the owner's saved record. group is every sealed limit of the
// token that names budgetID (SharedBudgetGroups), collected before any tool
// filtering, so the validator sees what is missing as well as what is there.
// allows reports whether the token's own scope allows a tool, so a validator
// can tell a key that was narrowed from one whose limits were cut. tool is the
// tool of the call being admitted, or "" when the caller is not admitting a
// call (a read): a validator may let a call to a tool the budget has nothing
// to do with (a price quote, the budget check itself) through when the group
// fails, and must refuse a call to a tool the budget governs. nil means
// the budget is live and the group is exactly what the owner's budget writes.
// ErrSharedBudgetUnavailable (wrapped or not) means the reference is not
// honoured. Any other error means the record could not be read; the call is
// refused and not retried here. The gate calls it before it reads or changes
// any counter, so a refused reference counts nothing.
type SharedBudgetValidator func(ctx context.Context, tenantID, budgetID string, group []toolcontrols.SpendLimit, allows func(tool string) bool, tool string) error

// SharedBudgetGroup is the sealed limits of one token that name one budget.
type SharedBudgetGroup struct {
	ID     string
	Limits []toolcontrols.SpendLimit
}

// SharedBudgetGroups collects, from every limit a token carries (not only the
// ones that cover one call), the sealed limits per budget id, in the order the
// ids first appear. A limit that names a budget without a seal is not part of
// any group: it has no authority, and the gate refuses the calls it covers.
func SharedBudgetGroups(all []toolcontrols.SpendLimit) []SharedBudgetGroup {
	var out []SharedBudgetGroup
	at := map[string]int{}
	for _, l := range all {
		if l.Budget == "" || !l.Sealed {
			continue
		}
		i, ok := at[l.Budget]
		if !ok {
			i = len(out)
			at[l.Budget] = i
			out = append(out, SharedBudgetGroup{ID: l.Budget})
		}
		out[i].Limits = append(out[i].Limits, l)
	}
	return out
}

const (
	// MsgSharedBudgetUnavailable refuses a call whose sealed budget reference
	// does not match a live budget of the token's tenant.
	MsgSharedBudgetUnavailable = "This agent's shared budget isn't available. Ask the owner to check the Budgets page."
	// MsgSharedBudgetCheckFailed refuses a call when the saved budget could
	// not be read.
	MsgSharedBudgetCheckFailed = "SatGate couldn't check this agent's shared budget. Try again in a minute."
	// MsgSharedBudgetNotCovered refuses an order tool, by the name it resolves
	// to, that none of the token's limits covers while the token carries a
	// shared budget.
	MsgSharedBudgetNotCovered = "This token's shared budget doesn't cover this order, so it was not sent. Ask the owner for a token whose budget covers it."
)

// NewSpendGate returns a gate over store. A nil store refuses every covered
// call (fail closed).
func NewSpendGate(store toolcontrols.SpendStore) *SpendGate { return &SpendGate{store: store} }

// budgetGoverns reports whether a shared budget can govern tool by its own name.
func (g *SpendGate) budgetGoverns(tool string) bool {
	if g != nil && g.BudgetGoverns != nil {
		return g.BudgetGoverns(tool)
	}
	return toolcontrols.SymbolCapTool(tool)
}

// held is one reservation the gate took for the call.
type held struct {
	res   toolcontrols.Reservation
	limit toolcontrols.SpendLimit
	total int64 // the counter after this reservation
}

// Admit implements CallGate.
func (g *SpendGate) Admit(ctx context.Context, call GateCall) (*GateAdmission, error) {
	return g.admit(ctx, call, nil)
}

// ReadOverages reads the applicable counters without reserving or releasing
// anything. It reports only limits known to be exceeded, in gate order. An
// unreadable limit is not an overage; authority and coverage checks still apply.
// This is diagnostic only, not an admission decision.
func (g *SpendGate) ReadOverages(ctx context.Context, call GateCall) []*GateRefusal {
	call.ReadOnly = true
	var over []*GateRefusal
	_, _ = g.admit(ctx, call, func(r *GateRefusal) { over = append(over, r) })
	return over
}

func (g *SpendGate) admit(ctx context.Context, call GateCall, report func(*GateRefusal)) (*GateAdmission, error) {
	all, err := call.Token.AllSpendLimits()
	if err != nil {
		return nil, fmt.Errorf("token controls: %w", err)
	}
	if len(all) == 0 {
		return nil, nil
	}
	// The token carries a limit, so the name this gate matches must be the
	// name the upstream reads. A name outside the plain set (spaces, Unicode
	// look-alikes, control characters) or a call whose top level reads two
	// ways (a repeated key, "Name" next to "name") could be one tool to the
	// upstream and another here, and it is refused for every tool on the
	// token, not only the covered ones. A case-variant of a plain name is
	// handled by SpendLimit.Covers, which ignores case.
	if !argrules.ValidToolName(call.Tool) || argrules.CheckCallShape(call.Params, call.Tool) != argrules.NumericFieldOK {
		return &GateAdmission{Refusal: spendRefusal(call.Tool, all[0],
			"this token has a spending limit, and this call's tool name or layout cannot be matched exactly to it, so the call was not sent")}, nil
	}
	// A tool listed under a name other than its own (a second broker's
	// place_crypto_order is robinhood-2_place_crypto_order) is the same order
	// tool to a shared budget: the budget, its coin caps and its counters
	// are written for the tool's own name. The gateway's own tool-name table
	// says which tool a name stands for (call.Origin); the name is never cut
	// apart to find out. When the table cannot say, an agent with a shared
	// budget places nothing: the name as sent could be any order tool.
	own := call.Tool
	if call.Origin.Listed && call.Origin.Renamed && call.Origin.Original != "" {
		own = call.Origin.Original
	}
	if call.Origin.Err != nil && !IsGatewayToolName(call.Tool) {
		if groups := SharedBudgetGroups(all); len(groups) > 0 {
			return &GateAdmission{Refusal: spendRefusalFor(groups[0].Limits[0], "", MsgSharedBudgetCheckFailed, nil)}, nil
		}
	}
	// ownName is the name a limit is matched, and its symbol read, under: the
	// tool's own name when the limit covers that, else the name as sent (a
	// limit the owner wrote for the renamed name itself).
	ownName := func(l toolcontrols.SpendLimit) string {
		if own != call.Tool && l.Budget != "" && l.Covers(own) {
			return own
		}
		return call.Tool
	}
	var limits []toolcontrols.SpendLimit
	for _, l := range all {
		// Only a shared budget's limits are matched through the original
		// name. A limit the owner wrote on the token itself covers the names
		// it lists (rule 7 in tool_names_gate.go is unchanged).
		if l.Covers(call.Tool) || l.Budget != "" && l.Covers(own) {
			limits = append(limits, l)
		}
	}
	// A sealed reference proves the issuer wrote the word, not that the owner
	// still has that budget, or that the token carries all of it. For every
	// budget the token names, the owner's saved record is checked against the
	// whole group the token carries, taken from all of its limits and not from
	// the ones that cover this call: a token missing the total, or a cap, or
	// with the total's tools cut, must not be saved by the limits that remain.
	// Nothing is counted before this passes. No validator means nothing is
	// honoured.
	for _, grp := range SharedBudgetGroups(all) {
		if g == nil || g.SharedBudgetValidator == nil {
			return &GateAdmission{Refusal: spendRefusalFor(grp.Limits[0], "", MsgSharedBudgetUnavailable, nil)}, nil
		}
		allows := call.Token.AllowsTool
		if own != call.Tool {
			// The key reaches the tool's own name through the renamed one:
			// the validator must find every limit the budget writes for it.
			allows = func(tool string) bool {
				return call.Token.AllowsTool(tool) || strings.EqualFold(tool, own) && call.Token.AllowsTool(call.Tool)
			}
		}
		err := g.SharedBudgetValidator(ctx, call.Token.TenantID, grp.ID, grp.Limits, allows, own)
		switch {
		case err == nil:
		case errors.Is(err, ErrSharedBudgetUnavailable):
			return &GateAdmission{Refusal: spendRefusalFor(grp.Limits[0], "", MsgSharedBudgetUnavailable, nil)}, nil
		default:
			log.Error().Err(err).Msg("spend limit: could not check a shared budget; call refused")
			return &GateAdmission{Refusal: spendRefusalFor(grp.Limits[0], "", MsgSharedBudgetCheckFailed, nil)}, nil
		}
	}
	if len(limits) == 0 {
		// A token that carries a shared budget places no order that none of
		// its limits covers. This is decided here, on the tool the call
		// resolves to (own) and the limits the token carries now; nothing the
		// key was made from is consulted, so an order tool that appeared
		// after the key was made is held to the same rule. It runs before any
		// counter is read or changed and before the call is forwarded.
		if groups := SharedBudgetGroups(all); len(groups) > 0 && g.budgetGoverns(own) {
			return &GateAdmission{Refusal: spendRefusalFor(groups[0].Limits[0], "", MsgSharedBudgetNotCovered, nil)}, nil
		}
		return nil, nil
	}
	if g == nil || g.store == nil {
		return nil, fmt.Errorf("no spend limit store is configured")
	}
	now := call.Now
	if g.now != nil {
		now = g.now()
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	// A limit that names a shared budget counts only when a budget_bind seal
	// covers the caveat that carries it. Anyone holding a token can append
	// caveats offline, so an unsealed reference is refused before any counter
	// is read or changed: it can neither spend from a budget nor read one.
	for _, l := range limits {
		if l.Budget != "" && (!l.Sealed || call.Token == nil || call.Token.TenantID == "") {
			return &GateAdmission{Refusal: spendRefusalFor(l, "",
				fmt.Sprintf("%s: this token refers to a shared budget that could not be confirmed, so the call was not sent", call.Tool), nil)}, nil
		}
	}

	// Classification cannot bypass control shape, saved-budget, coverage or
	// seal validation above. A router label alone grants no exemption.
	var countedFraction *big.Rat
	skippedDollars := false
	if (g.DollarBudgetExempt != nil || g.DollarBudgetCountedFraction != nil) && call.Origin.Listed && call.Origin.Err == nil &&
		call.Origin.Service != "" && call.Origin.Original != "" &&
		(call.Origin.Renamed || call.Origin.Original == call.Tool) {
		service := call.Origin.Service
		if g.ClosingSellBroker != nil && g.ClosingSellBroker(ctx, call) {
			service = "robinhood"
		}
		if order, ok := toolcontrols.RobinhoodSellDollarBudgetRule.ReadOrderOfCall(
			call.Params, call.Tool, service, call.Origin.Original); ok {
			if g.DollarBudgetCountedFraction != nil {
				fraction, err := g.DollarBudgetCountedFraction(ctx, call, order)
				if err == nil && fraction != nil && fraction.Sign() >= 0 && fraction.Cmp(big.NewRat(1, 1)) < 0 {
					countedFraction = new(big.Rat).Set(fraction)
				}
			} else if exempt, err := g.DollarBudgetExempt(ctx, call, order); exempt && err == nil {
				countedFraction = new(big.Rat)
			}
		}
	}

	var callID string
	if report == nil {
		callID = g.callID(ctx, call)
	}
	var taken []held
	giveBack := func() {
		for i := len(taken) - 1; i >= 0; i-- {
			g.release(ctx, taken[i].res)
		}
	}
	var symbol string

	// A call is valued once per order tool it stands for, and every value
	// limit it meets reserves that one number.
	// A limit with value event_max_cost values the call under its schema
	// (argrules.EventOrderMaxCostOfCall), once per schema.
	type costResult struct {
		cost    argrules.OrderCost
		why     argrules.OrderCostWhy
		closing bool // an event contract order that can only close a position
	}
	costs := map[string]costResult{}
	valueOf := func(l toolcontrols.SpendLimit) costResult {
		name := ownName(l)
		if l.Value == argrules.EventCostBasis {
			name = "\x00event:" + l.Schema
		}
		if r, ok := costs[name]; ok {
			return r
		}
		var r costResult
		if l.Value == argrules.EventCostBasis {
			ev, why := call.eventOrderCost(l.Schema)
			r = costResult{cost: argrules.OrderCost{Units: ev.Units}, why: why, closing: ev.Closing}
		} else {
			r.cost, r.why = call.orderCost(name)
		}
		costs[name] = r
		return r
	}
	// A host with durable post-placement accounting must know the exact
	// counter/window and the undiscounted amount before admission. If it
	// cannot establish that liability, apply the ordinary gate instead.
	if countedFraction != nil && report == nil && g.PrepareClosingSellCounters != nil {
		var candidates []ClosingSellCounter
		for _, l := range limits {
			if !skipsClosingSellDollarLimit(l) {
				continue
			}
			var full int64
			var ok bool
			if l.Value != "" {
				v := valueOf(l)
				full, ok = v.cost.Units, v.why.Valued()
			} else {
				a, why := argrules.ReadNumericField(call.Params, call.Tool, l.Field)
				if why == argrules.NumericFieldOK {
					full, ok = amountUnits(a)
				}
			}
			if !ok {
				countedFraction = nil
				break
			}
			_, _, end := l.WindowBounds(now)
			candidates = append(candidates, ClosingSellCounter{
				Reservation: toolcontrols.Reservation{Key: counterKey(call.Token.TenantID, counterName(l), windowIDOf(l, now)),
					CallID: callID, Units: full, Max: l.MaxUnits(), ExpiresAt: end.Add(counterGrace)},
				Counted: prorateClosingSellUnits(full, countedFraction),
			})
		}
		if countedFraction != nil && len(candidates) != 0 && !g.PrepareClosingSellCounters(ctx, call, candidates) {
			countedFraction = nil
		}
	}

	for _, l := range limits {
		sym := ""
		deny := func(msg string, remaining *int64) *GateAdmission {
			giveBack()
			return &GateAdmission{Refusal: spendRefusalFor(l, sym, msg, remaining)}
		}
		if l.ID == "" {
			if report != nil {
				continue
			}
			// A limit with no identity has no counter. Never skip it.
			giveBack()
			return nil, fmt.Errorf("a spending limit has no counter id")
		}
		closeApplies := countedFraction != nil && skipsClosingSellDollarLimit(l)
		if closeApplies && countedFraction.Sign() == 0 {
			skippedDollars = true
			continue // no dollar reads, reserves, charges or settlement releases
		}
		key := counterKey(call.Token.TenantID, counterName(l), windowIDOf(l, now))
		if len(l.Symbols) > 0 {
			raw, why := argrules.ReadStringField(call.Params, call.Tool, toolcontrols.SymbolField)
			verdict, canon := l.CheckSymbol(ownName(l), raw, why == argrules.NumericFieldOK)
			switch verdict {
			case toolcontrols.SymbolOther:
				continue // another symbol: this limit does not touch the call
			case toolcontrols.SymbolUnreadable:
				if report != nil {
					continue
				}
				return deny(fmt.Sprintf("%s: this token caps spending by symbol, and the call has no %s the cap can read, so the limit cannot be checked; send the symbol as plain text such as BTC or BTC-USD",
					call.Tool, toolcontrols.SymbolField), nil), nil
			case toolcontrols.SymbolAmbiguous:
				if report != nil {
					continue
				}
				// canon is the stem from the cap's own list, not the agent's
				// text. The form maps to exactly this one capped symbol, so
				// the refusal names it and says what is left under that cap,
				// in the words the other cap refusals use. The reference was
				// confirmed sealed above, so reading its counter (read only)
				// is allowed; an unsealed one never gets this far.
				sym = canon
				left := g.remainingAt(ctx, l, key)
				return deny(fmt.Sprintf("%s: this token caps %s, and a symbol ending in USD with no hyphen could mean that coin or another; send the symbol as %q%s",
					call.Tool, canon, canon, leftPhrase(l, sym, left)), left), nil
			}
			sym = canon
		}
		var units int64
		var marketBuy bool
		var marketCost argrules.OrderCost
		var marketWhy argrules.OrderCostWhy
		if l.Value == "" && l.Field == "dollar_amount" {
			marketCost, marketWhy, marketBuy = call.MarketBuyCost()
		}
		if l.Value != "" {
			v := valueOf(l)
			if !v.why.Valued() {
				if report != nil {
					continue
				}
				return deny(valueRefusal(call.Tool, v.why), g.remainingAt(ctx, l, key)), nil
			}
			if v.closing {
				// An event contract order that can only close a position is
				// not counted against a cost limit. Every other check on it
				// still runs (the EventGate's market checks, argument rules).
				continue
			}
			units = v.cost.Units
		} else if marketBuy {
			if !marketWhy.Valued() {
				if report != nil {
					continue
				}
				return deny(valueRefusal(call.Tool, marketWhy), g.remainingAt(ctx, l, key)), nil
			}
			units = marketCost.Units
		} else {
			amount, why := argrules.ReadNumericField(call.Params, call.Tool, l.Field)
			if why != argrules.NumericFieldOK {
				if report != nil {
					continue
				}
				return deny(fmt.Sprintf("%s: this token has a limit of %s on %s, and %s, so the limit cannot be checked%s",
					call.Tool, limitPhrase(l), l.Field, fieldReason(why), sendFieldHint(l, why)), g.remainingAt(ctx, l, key)), nil
			}
			var ok bool
			units, ok = amountUnits(amount)
			if !ok {
				if report != nil {
					continue
				}
				rem := g.remainingAt(ctx, l, key)
				return deny(overMessage(call.Tool, l, sym, rem), rem), nil
			}
		}
		if closeApplies && units > 0 {
			units = prorateClosingSellUnits(units, countedFraction)
		}
		over := func(total int64) *GateRefusal {
			left := leftUnits(l.MaxUnits(), total)
			var sharedLeft *int64
			if l.Budget != "" || len(l.Symbols) > 0 {
				sharedLeft = &left
			}
			r := spendRefusalFor(l, sym, overMessage(call.Tool, l, sym, sharedLeft), sharedLeft)
			r.SpendLimitID = l.ID
			if closeApplies || marketBuy || l.Value == argrules.OrderCostBasis && strings.EqualFold(ownName(l), "place_crypto_order") {
				r.Data["cost"] = formatUnits(units)
				r.Data["remaining"] = formatUnits(left)
			}
			return r
		}
		if report != nil {
			total, err := g.store.Total(ctx, key)
			if err == nil && units > l.MaxUnits()-total {
				report(over(total))
			}
			continue
		}
		_, _, end := l.WindowBounds(now)
		res := toolcontrols.Reservation{
			Key:       key,
			CallID:    callID,
			Units:     units,
			Max:       l.MaxUnits(),
			ExpiresAt: end.Add(counterGrace),
		}
		// Two limits of one call can name one counter (the same budget twice).
		// It is counted once; limits that disagree on the maximum are refused.
		if prev := heldAt(taken, key); prev != nil {
			if prev.res.Max != res.Max {
				return deny(fmt.Sprintf("%s: this token lists the same shared budget with two different limits, so the call was not sent", call.Tool), nil), nil
			}
			continue
		}
		out, err := g.store.Reserve(ctx, res)
		if err != nil {
			giveBack()
			return nil, fmt.Errorf("spend limit store: %w", err)
		}
		switch out.Status {
		case toolcontrols.OverLimit:
			giveBack()
			return &GateAdmission{Refusal: over(out.Total)}, nil
		case toolcontrols.Duplicate:
			// The earlier call with this id holds a reservation. Do not
			// release it from here, and do not forward a second copy.
			giveBack()
			return &GateAdmission{Refusal: &GateRefusal{
				Code:    DenialDuplicateRequest,
				Message: fmt.Sprintf("%s: this request id was already used for the same call; send it with a new id to try again", call.Tool),
			}}, nil
		}
		taken = append(taken, held{res: res, limit: l, total: out.Total})
		if sym != "" {
			symbol = sym
		}
	}
	if report != nil {
		return nil, nil
	}
	if len(taken) == 0 {
		if skippedDollars {
			return &GateAdmission{Detail: GateReceiptDetail{ClosingSellDollarBudgetExempt: true}}, nil
		}
		return nil, nil // every limit was for another symbol
	}

	first := taken[0]
	detail := GateReceiptDetail{
		ClosingSellDollarBudgetExempt: skippedDollars,
		ArgumentField:                 first.limit.Field,
		Window:                        string(first.limit.Window),
		Limit:                         first.limit.Max,
		WindowTotal:                   formatUnits(first.total),
		Symbol:                        symbol,
	}
	order := argrules.IsOrderTool(own)
	if g.ReceiptOrder != nil {
		order = g.ReceiptOrder(own)
	} else {
		for _, h := range taken {
			order = order || h.limit.Value == argrules.EventCostBasis
		}
	}
	detail.Limits = make([]GateLimitReceipt, len(taken))
	for i, h := range taken {
		if h.limit.Budget != "" {
			detail.Shared = true
		}
		detail.Limits[i] = GateLimitReceipt{
			Window:      string(h.limit.Window),
			Limit:       h.limit.Max,
			WindowTotal: formatUnits(h.total),
			Shared:      h.limit.Budget != "",
		}
		if order {
			detail.Limits[i].Unit, detail.Limits[i].Counts = spendReceiptBasis(h.limit)
		}
	}
	detail.SpendUnit, detail.SpendCounts = detail.Limits[0].Unit, detail.Limits[0].Counts
	return &GateAdmission{
		Detail: detail,
		Settle: func(ctx context.Context, o GateOutcome) {
			if o.Succeeded {
				return // the amount stays counted
			}
			if o.Unknown {
				// The call was sent and SatGate cannot tell whether it ran.
				// A lost reply is not a refusal: the order may have been
				// placed. Money that may have been spent stays counted.
				log.Warn().Str("tool", call.Tool).Int("limits", len(taken)).
					Msg("spend limit: outcome unknown; reservation kept")
				return
			}
			giveBack()
		},
	}, nil
}

// Round the still-counted amount up, never down. The fraction is in (0,1)
// so the result fits in the original unit count.
func prorateClosingSellUnits(units int64, fraction *big.Rat) int64 {
	n := new(big.Int).Mul(big.NewInt(units), fraction.Num())
	q, rem := new(big.Int).QuoRem(n, fraction.Denom(), new(big.Int))
	if rem.Sign() != 0 {
		q.Add(q, big.NewInt(1))
	}
	return q.Int64()
}

// ClosingSellCounter describes the undiscounted and admitted charge.
type ClosingSellCounter struct {
	Reservation toolcontrols.Reservation // full ordinary charge, original window
	Counted     int64                    // units admitted now
}

// Symbol caps and non-dollar controls apply to the entire order.
func skipsClosingSellDollarLimit(l toolcontrols.SpendLimit) bool {
	return len(l.Symbols) == 0 && (l.Window == toolcontrols.WindowDay || l.Window == toolcontrols.WindowWeek) &&
		(l.Value == argrules.OrderCostBasis || l.Value == "" && toolcontrols.IsDollarField(l.Field))
}

func spendReceiptBasis(l toolcontrols.SpendLimit) (unit, counts string) {
	switch l.Value {
	case "":
		return toolcontrols.SpendFieldUnit(l.Field), l.Field
	case argrules.OrderCostBasis:
		return "USD", l.Value
	default:
		// A registered event schema supplies a price, not its denomination.
		return "", l.Value
	}
}

func heldAt(taken []held, key string) *held {
	for i := range taken {
		if taken[i].res.Key == key {
			return &taken[i]
		}
	}
	return nil
}

// counterName names the counter a limit spends from, apart from tenant and
// window. A limit with no budget is named by its caveat word, so a token and
// the children that inherit its words share it. A limit with a budget is named
// by the budget, so every token minted into the budget shares it, whatever its
// words. A symbol cap inside a budget has a counter of its own per kind and
// symbol list, apart from the budget's total.
func counterName(l toolcontrols.SpendLimit) string {
	if l.Budget == "" {
		return l.ID
	}
	name := "b:" + l.Budget
	if len(l.Symbols) > 0 {
		name += ":s:" + l.SymbolKind() + ":" + strings.Join(l.Symbols, ",")
	}
	return name
}

func windowIDOf(l toolcontrols.SpendLimit, now time.Time) string {
	id, _, _ := l.WindowBounds(now)
	return id
}

// remainingAt reads what is left under a budget or symbol cap, for the
// refusal's data. It returns nil for any other limit (their refusals carry no
// remaining), and when the counter cannot be read (the refusal stands without it).
func (g *SpendGate) remainingAt(ctx context.Context, l toolcontrols.SpendLimit, key string) *int64 {
	if l.Budget == "" && len(l.Symbols) == 0 {
		return nil
	}
	total, err := g.store.Total(ctx, key)
	if err != nil {
		return nil
	}
	left := leftUnits(l.MaxUnits(), total)
	return &left
}

// leftUnits is max minus total, never below zero.
func leftUnits(max, total int64) int64 {
	if total >= max {
		return 0
	}
	return max - total
}

// logCounter names a counter in a log line without writing its key, which
// holds a budget id.
func logCounter(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])[:12]
}

// sendFieldHint tells an agent that sent a quantity what to send instead.
func sendFieldHint(l toolcontrols.SpendLimit, why string) string {
	if why != argrules.NumericFieldMissing || !strings.HasPrefix(toolcontrols.FormatAmount(l.Field, "1"), "$") {
		return ""
	}
	return fmt.Sprintf("; send %s instead of quantity", l.Field)
}

// overMessage is the text for a call that would pass a limit. For a budget or a
// symbol cap it ends with what is left, in words and numbers only: never the
// budget's id or its owner's name.
func overMessage(tool string, l toolcontrols.SpendLimit, symbol string, left *int64) string {
	var who string
	switch {
	case l.Budget != "" && symbol != "":
		who = fmt.Sprintf("the limit for %s in the budget shared by your agents is %s", symbol, limitPhrase(l))
	case l.Budget != "":
		who = fmt.Sprintf("the limit shared by your agents is %s", limitPhrase(l))
	case symbol != "":
		who = fmt.Sprintf("this token's limit for %s is %s", symbol, limitPhrase(l))
	default:
		who = fmt.Sprintf("this token's limit is %s", limitPhrase(l))
	}
	if l.Value != "" {
		return fmt.Sprintf("%s: %s, counting each order at the most it can cost; this order would go over it", tool, who) + leftPhrase(l, symbol, left)
	}
	return fmt.Sprintf("%s: %s on %s; this order would go over it", tool, who, l.Field) + leftPhrase(l, symbol, left)
}

// valueRefusal is the text for a call a value limit cannot count. The reason
// is one of argrules' fixed phrases and never holds a value from the call.
func valueRefusal(tool string, why argrules.OrderCostWhy) string {
	return fmt.Sprintf("%s: this token counts each order at the most it can cost, and %s, so it was not sent", tool, why)
}

// leftPhrase is the closing words of a budget or symbol-cap refusal: how much
// is left, for whom. It is empty for any other limit and when the counter
// could not be read.
func leftPhrase(l toolcontrols.SpendLimit, symbol string, left *int64) string {
	if left == nil || (l.Budget == "" && symbol == "") {
		return ""
	}
	msg := "; " + toolcontrols.FormatAmount(l.Field, formatUnits(*left)) + " is left " + l.Window.Today()
	switch {
	case symbol != "" && l.Budget != "":
		msg += " for " + symbol + " in the budget shared by your agents"
	case symbol != "":
		msg += " for " + symbol
	default:
		msg += " in the budget shared by your agents"
	}
	return msg
}

func (g *SpendGate) callID(ctx context.Context, call GateCall) string {
	if call.RequestID == "" {
		// A request with no id cannot be recognised as a retry: each is its
		// own call.
		var n [16]byte
		if _, err := rand.Read(n[:]); err == nil {
			return hex.EncodeToString(n[:])
		}
	}
	h := sha256.New()
	h.Write([]byte(call.RequestID))
	h.Write([]byte{0})
	sum := sha256.Sum256(call.Params)
	h.Write(sum[:])
	if g.CallScope != nil {
		h.Write([]byte{0})
		h.Write([]byte(g.CallScope(ctx)))
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// release gives a reservation back. It runs on a context that survives the
// caller going away, because the call has ended either way.
func (g *SpendGate) release(ctx context.Context, r toolcontrols.Reservation) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := g.store.Release(rctx, r); err != nil {
		// The counter stays higher than the real spend until the window ends:
		// the safe direction. Say so loudly.
		log.Error().Err(err).Str("counter", logCounter(r.Key)).Msg("could not release a spend reservation; the window total stays counted")
	}
}

func spendRefusal(tool string, l toolcontrols.SpendLimit, message string) *GateRefusal {
	return spendRefusalFor(l, "", message, nil)
}

// spendRefusalFor is the refusal for limit l. For a limit with a shared budget
// or a symbol cap the data and the receipt say so, with the canonical symbol
// and what is left when it was read. Never an id or a name.
func spendRefusalFor(l toolcontrols.SpendLimit, symbol, message string, remaining *int64) *GateRefusal {
	r := &GateRefusal{
		Code:    toolcontrols.DenialCodeSpendLimit,
		Message: message,
		Data: map[string]interface{}{
			"field":  l.Field,
			"window": string(l.Window),
			"limit":  l.Max,
		},
		Detail: GateReceiptDetail{
			DenialCode:    toolcontrols.DenialCodeSpendLimit,
			ArgumentField: l.Field,
			Window:        string(l.Window),
			Limit:         l.Max,
			SpendUnit:     toolcontrols.SpendFieldUnit(l.Field),
			SpendCounts:   l.Field,
		},
	}
	if l.Budget != "" {
		r.Data["shared"] = true
		r.Detail.Shared = true
	}
	if symbol != "" {
		r.Data["symbol"] = symbol
		r.Detail.Symbol = symbol
	}
	if remaining != nil {
		r.Data["remaining"] = formatUnits(*remaining)
		r.Detail.Remaining = formatUnits(*remaining)
	}
	return r
}

func limitPhrase(l toolcontrols.SpendLimit) string {
	return fmt.Sprintf("%s %s", toolcontrols.FormatAmount(l.Field, l.Max), l.Window.Phrase())
}

func fieldReason(why string) string {
	switch why {
	case argrules.NumericFieldMissing:
		return "the call has no value for it"
	case argrules.NumericFieldNotNumber:
		return "the value is not a plain number"
	}
	return "the call could not be read"
}

func counterKey(tenant, limitID, windowID string) string {
	return "satgate:spendlimit:" + tenant + ":" + limitID + ":" + windowID
}

// amountUnits is the amount in 10^-8 units, rounded up so it is never
// undercounted. A negative amount, or one too large to count, is not accepted.
func amountUnits(d *argrules.Decimal) (int64, bool) {
	r := d.Rat()
	if r.Sign() < 0 {
		return 0, false
	}
	scaled := new(big.Rat).Mul(r, new(big.Rat).SetInt64(100000000))
	q, rem := new(big.Int).QuoRem(scaled.Num(), scaled.Denom(), new(big.Int))
	if rem.Sign() != 0 {
		q.Add(q, big.NewInt(1))
	}
	if !q.IsInt64() {
		return 0, false
	}
	return q.Int64(), true
}

// formatUnits writes 10^-8 units as a plain decimal with no trailing zeros.
func formatUnits(u int64) string {
	whole, frac := u/100000000, u%100000000
	if frac == 0 {
		return fmt.Sprintf("%d", whole)
	}
	return fmt.Sprintf("%d.%s", whole, strings.TrimRight(fmt.Sprintf("%08d", frac), "0"))
}
