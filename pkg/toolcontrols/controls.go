// Package toolcontrols holds the token constraints that need state across
// calls, where argument rules (pkg/argrules) look at one call only.
//
// A spending limit says: this token may spend at most Max in total, over a
// calendar day or an ISO week in a named time zone, summing one numeric
// argument (for example dollar_amount) of the calls to the listed tools that
// went through. The gateway reserves the amount before it forwards the call
// and gives it back only when it knows the call did not run: it was never
// sent, or the upstream answered with a JSON-RPC protocol error that means the
// request was not processed (-32700, -32600, -32601, -32602). A call that was
// sent and whose outcome is unknown keeps its reservation: a timeout, a
// connection closed after the send, an unreadable reply, any other JSON-RPC
// error, or a result with isError=true. An order the broker rejects therefore
// still counts toward the total.
//
// # Wire format
//
// Controls ride in a scope caveat, like argument rules, and for the same
// reason (a verifier that does not know them must deny, not ignore them):
//
//	scope = argrules:ctl:v1:<nonce>:<base64url(JSON)>
//
// The word starts with argrules:, so every verifier built before controls,
// and every verifier that knows rules but not controls, refuses a token that
// carries one (see macaroon.ArgumentRulesScopePrefix and
// argrules.ControlScopePrefix). The nonce is 32 hex characters, fresh for
// every minted caveat. It is also the identity of the limit: the counter is
// keyed by the caveat word, so a token delegated from this one carries the same
// word and spends from the same counter. A holder cannot get a fresh allowance
// by delegating.
//
// JSON document (version 1):
//
//	{"v":1,"spend_limits":[{"tools":["place_crypto_order"],"field":"dollar_amount",
//	  "max":"200","window":"day","tz":"America/New_York"}]}
//
// A limit may also share its total across tokens, and may count only some
// symbols (see symbols.go):
//
//	{"v":1,"spend_limits":[
//	  {"tools":["place_crypto_order"],"field":"dollar_amount","max":"200","window":"day","tz":"America/New_York","budget":"<24 chars [a-z0-9]>"},
//	  {"tools":["place_crypto_order"],"field":"dollar_amount","max":"50","window":"day","tz":"America/New_York","budget":"<same id>","symbols":["BTC"]}]}
//
// "budget" names a shared budget written by the minting service. The counter
// is then named by the tenant and the budget instead of the caveat word, so
// every token minted into the budget spends from one total. It counts only
// when a budget_bind seal covers the caveat (see CollectSealed). "symbols"
// restricts the limit to calls whose canonical symbol is listed. A release that
// predates these keys refuses the document (unknown key): it fails closed.
//
// An "ask me" constraint holds calls above a threshold for the owner's
// approval (see approval.go):
//
//	{"v":1,"approvals":[{"tools":["place_crypto_order"],"field":"dollar_amount","above":"50"}]}
//
// # Order cost (opt-in)
//
// A spending limit or an "ask me" rule that sums or compares one named field
// cannot value a limit order, which states a quantity and a price instead of
// dollar_amount. Either may carry "value":"order_max_cost":
//
//	{"tools":["place_equity_order"],"field":"dollar_amount","max":"300","window":"day","value":"order_max_cost"}
//
// The limit or rule then counts each order at the most it can cost, by
// argrules.OrderMaxCost: dollar_amount, or quantity times limit_price for a day
// limit order of shares. It is the same function the per-order cap (the "order"
// condition with max_cost, in pkg/argrules) uses, so a call has one value on
// every path. An order that does not fill still counts until the day or week
// resets. The key is accepted only with field dollar_amount and only on
// place_equity_order and place_crypto_order (any letter case); it may share a
// limit with "budget" and "symbols". A document without the key means what it
// always meant, and its canonical form is unchanged. A release that predates
// the key refuses the document (unknown key): it fails closed.
//
// # Event contract orders (opt-in)
//
// A spending limit or an "ask me" rule may instead carry
// "value":"event_max_cost" with "schema":"<name>": it then counts each event
// contract order at the most it can cost, by argrules.EventOrderMaxCost under
// that value schema. The document may also carry "event_markets" and
// "event_stakes". See event.go. A schema that is not registered in the
// process refuses the document.
//
// Unknown keys, repeated keys, a missing key other than tz, and anything over
// the size limits are errors at mint and at verify.
package toolcontrols

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"
	_ "time/tzdata" // zone names must resolve on a minimal image

	"github.com/satgate-io/satgate/pkg/argrules"
)

// Size limits, enforced when controls are minted and parsed.
const (
	MaxDocBytes             = 8 * 1024
	MaxControlCaveats       = 4 // control caveats on one token
	MaxSpendLimits          = 8 // spending limits over all caveats
	MaxApprovalRules        = 8 // "ask me" rules over all caveats
	MaxToolsPerLimit        = 8
	BudgetIDLen             = 24 // characters of [a-z0-9] in a shared budget id
	MaxScale                = 8  // fractional digits kept for amounts
	MaxWholeDigits          = 10 // digits before the point in a limit
	DefaultTimeZone         = "America/New_York"
	version                 = 1
	scopePrefix             = argrules.ControlScopePrefix + "v1:"
	nonceHexLen             = 32
	maxJSONNesting          = 8
	unitsPerOne       int64 = 100000000 // 10^MaxScale
)

// DenialCodeSpendLimit is the stable code of a call refused by a spending
// limit. It is the error code in the JSON-RPC data and the denial_code signed
// into the receipt.
const DenialCodeSpendLimit = "TOOL_SPEND_LIMIT_DENIED"

// ErrInvalid wraps every parse and validation failure.
var ErrInvalid = errors.New("invalid tool controls")

func ctlErr(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// Window is how long a spending limit's total runs before it starts again.
type Window string

const (
	WindowDay  Window = "day"
	WindowWeek Window = "week"
)

// SpendLimit caps the sum of one numeric argument over a window.
type SpendLimit struct {
	// Tools are the tools the limit covers, sorted. One limit counts the
	// calls to all of them together.
	Tools []string
	// Field is the top-level argument that is summed.
	Field string
	// Max is the owner's total for the window, as written (a plain decimal).
	Max string
	// Window is "day" or "week".
	Window Window
	// TZ is an IANA zone name. Windows start at midnight in this zone.
	TZ string

	// Budget, when set, names a shared budget (24 characters of [a-z0-9],
	// written by the minting service). The counter is then named by the budget
	// and the tenant instead of by the caveat word, so every token that names
	// the same budget spends from one total. The reference counts only when a
	// budget_bind seal covers the caveat that carries it (see Sealed).
	Budget string
	// Symbols, when set, restricts the limit to calls whose canonical symbol
	// is on the list (1 to MaxSymbolsPerLimit entries, each already in
	// canonical form, sorted). See symbols.go.
	Symbols []string
	// Value, when set, is argrules.OrderCostBasis ("order_max_cost"): the limit
	// counts each call at the most it can cost (argrules.OrderMaxCost) instead
	// of reading Field. Field must then be dollar_amount and every tool an
	// order tool. Empty means the limit reads Field, as before.
	//
	// It may instead be argrules.EventCostBasis ("event_max_cost"): the limit
	// counts each event contract order at the most it can cost
	// (argrules.EventOrderMaxCost under Schema). Field must then be
	// dollar_amount; the tools may be any tools.
	Value string
	// Schema is the value schema of an event_max_cost limit, registered in
	// this process. It is set exactly when Value is event_max_cost.
	Schema string

	// ID names the limit's counter: the hex SHA-256 prefix of the caveat word
	// it was read from. It is set by Collect and ParseScopeValue; a limit
	// built by hand has no ID and cannot be enforced.
	ID string
	// Sealed is set by CollectSealed when the caveat the limit was read from
	// is covered by a valid budget_bind seal. It is never read from the
	// document. A limit with a Budget that is not Sealed refuses every call it
	// covers and never touches a counter.
	Sealed bool

	max   *big.Rat
	units int64
	loc   *time.Location
}

// Doc is the decoded controls document.
type Doc struct {
	SpendLimits []SpendLimit
	Approvals   []ApprovalRule
	// EventMarkets and EventStakes are the event contract controls (event.go).
	EventMarkets []EventMarketRule
	EventStakes  []EventStakeLimit
}

// Covers reports whether the limit counts calls to tool. Names match without
// regard to letter case: a scope that allows "Place_Crypto_Order" must not be
// a way round a limit written for "place_crypto_order", because an upstream
// may read the two as one tool. strings.EqualFold also folds the few
// non-ASCII letters that fold to an ASCII one (the Kelvin sign, the long s),
// which only widens what is counted. A tool name with anything outside the
// plain set (see SpendGate.Admit) is refused before this is asked.
func (l SpendLimit) Covers(tool string) bool {
	for _, t := range l.Tools {
		if strings.EqualFold(t, tool) {
			return true
		}
	}
	return false
}

// MaxUnits is Max as a whole number of 10^-8 units.
func (l SpendLimit) MaxUnits() int64 { return l.units }

// Location is the limit's time zone.
func (l SpendLimit) Location() *time.Location { return l.loc }

// ParseJSON parses the version-1 document strictly.
func ParseJSON(doc []byte) (*Doc, error) {
	if len(doc) == 0 {
		return nil, ctlErr("empty document")
	}
	if len(doc) > MaxDocBytes {
		return nil, ctlErr("document is larger than %d bytes", MaxDocBytes)
	}
	if err := argrules.CheckDuplicateKeys(doc, maxJSONNesting); err != nil {
		return nil, ctlErr("%v", err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(doc, &top); err != nil || top == nil {
		return nil, ctlErr("document must be an object")
	}
	var limitsRaw, approvalsRaw, marketsRaw, stakesRaw json.RawMessage
	sawV := false
	for k, v := range top {
		switch k {
		case "v":
			if strings.TrimSpace(string(v)) != "1" {
				return nil, ctlErr("unsupported version")
			}
			sawV = true
		case "spend_limits":
			limitsRaw = v
		case "approvals":
			approvalsRaw = v
		case "event_markets":
			marketsRaw = v
		case "event_stakes":
			stakesRaw = v
		default:
			return nil, ctlErr("unknown document key %q", clip(k))
		}
	}
	if !sawV {
		return nil, ctlErr("document needs v")
	}
	out := &Doc{}
	if limitsRaw != nil {
		var list []json.RawMessage
		if err := json.Unmarshal(limitsRaw, &list); err != nil {
			return nil, ctlErr("spend_limits must be a list")
		}
		if len(list) == 0 {
			return nil, ctlErr("spend_limits is empty")
		}
		if len(list) > MaxSpendLimits {
			return nil, ctlErr("more than %d spending limits", MaxSpendLimits)
		}
		for _, raw := range list {
			l, err := parseSpendLimit(raw)
			if err != nil {
				return nil, err
			}
			out.SpendLimits = append(out.SpendLimits, l)
		}
	}
	if approvalsRaw != nil {
		var list []json.RawMessage
		if err := json.Unmarshal(approvalsRaw, &list); err != nil {
			return nil, ctlErr("approvals must be a list")
		}
		if len(list) == 0 {
			return nil, ctlErr("approvals is empty")
		}
		if len(list) > MaxApprovalRules {
			return nil, ctlErr("more than %d approval rules", MaxApprovalRules)
		}
		for _, raw := range list {
			a, err := parseApprovalRule(raw)
			if err != nil {
				return nil, err
			}
			out.Approvals = append(out.Approvals, a)
		}
	}
	if marketsRaw != nil {
		list, err := parseEventList(marketsRaw, "event_markets", MaxEventMarketRules, parseEventMarketRule)
		if err != nil {
			return nil, err
		}
		out.EventMarkets = list
	}
	if stakesRaw != nil {
		list, err := parseEventList(stakesRaw, "event_stakes", MaxEventStakes, parseEventStakeLimit)
		if err != nil {
			return nil, err
		}
		out.EventStakes = list
	}
	if out.empty() {
		return nil, ctlErr("document has no controls")
	}
	return out, nil
}

func parseSpendLimit(raw json.RawMessage) (SpendLimit, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return SpendLimit{}, ctlErr("a spending limit must be an object")
	}
	var l SpendLimit
	var sawTools, sawField, sawMax, sawWindow, sawValue, sawSchema bool
	for k, v := range obj {
		switch k {
		case "tools":
			if err := json.Unmarshal(v, &l.Tools); err != nil {
				return SpendLimit{}, ctlErr("tools must be a list of names")
			}
			sawTools = true
		case "field":
			if err := json.Unmarshal(v, &l.Field); err != nil {
				return SpendLimit{}, ctlErr("field must be a string")
			}
			sawField = true
		case "max":
			// Written as a JSON string so no tool rounds it.
			if err := json.Unmarshal(v, &l.Max); err != nil {
				return SpendLimit{}, ctlErr("max must be a string holding a plain decimal")
			}
			sawMax = true
		case "window":
			var w string
			if err := json.Unmarshal(v, &w); err != nil {
				return SpendLimit{}, ctlErr("window must be a string")
			}
			l.Window = Window(w)
			sawWindow = true
		case "tz":
			if err := json.Unmarshal(v, &l.TZ); err != nil {
				return SpendLimit{}, ctlErr("tz must be a string")
			}
		case "budget":
			if err := json.Unmarshal(v, &l.Budget); err != nil {
				return SpendLimit{}, ctlErr("budget must be a string")
			}
			if !ValidBudgetID(l.Budget) {
				return SpendLimit{}, ctlErr("budget is not a budget id")
			}
		case "symbols":
			if err := json.Unmarshal(v, &l.Symbols); err != nil || l.Symbols == nil {
				return SpendLimit{}, ctlErr("symbols must be a list of symbols")
			}
		case "value":
			if err := json.Unmarshal(v, &l.Value); err != nil {
				return SpendLimit{}, ctlErr("value must be a string")
			}
			sawValue = true
		case "schema":
			if err := json.Unmarshal(v, &l.Schema); err != nil {
				return SpendLimit{}, ctlErr("schema must be a string")
			}
			sawSchema = true
		default:
			return SpendLimit{}, ctlErr("unknown spending limit key %q", clip(k))
		}
	}
	if !sawTools || !sawField || !sawMax || !sawWindow {
		return SpendLimit{}, ctlErr("a spending limit needs tools, field, max and window")
	}
	if sawValue && l.Value == "" {
		// An empty value is not "no value": refuse it rather than read it as
		// the old meaning.
		return SpendLimit{}, ctlErr("value must be %q", argrules.OrderCostBasis)
	}
	if sawSchema && l.Schema == "" {
		return SpendLimit{}, ctlErr("schema must name a value schema")
	}
	if err := l.validate(); err != nil {
		return SpendLimit{}, err
	}
	return l, nil
}

// validate checks every field and fills the derived values.
func (l *SpendLimit) validate() error {
	if len(l.Tools) == 0 || len(l.Tools) > MaxToolsPerLimit {
		return ctlErr("a spending limit covers 1 to %d tools", MaxToolsPerLimit)
	}
	seen := map[string]bool{}
	for _, t := range l.Tools {
		if !argrules.ValidToolName(t) {
			return ctlErr("tool name is not allowed")
		}
		if seen[t] {
			return ctlErr("a tool is listed twice")
		}
		seen[t] = true
	}
	sort.Strings(l.Tools)
	if !argrules.ValidFieldName(l.Field) {
		return ctlErr("field name is not allowed")
	}
	switch l.Window {
	case WindowDay, WindowWeek:
	default:
		return ctlErr("window must be %q or %q", WindowDay, WindowWeek)
	}
	if l.TZ == "" {
		l.TZ = DefaultTimeZone
	}
	loc, err := loadZone(l.TZ)
	if err != nil {
		return err
	}
	l.loc = loc
	d, err := argrules.ParseDecimal(l.Max)
	if err != nil {
		return ctlErr("max is not a plain decimal")
	}
	rat := d.Rat()
	if rat.Sign() <= 0 {
		return ctlErr("max must be above zero")
	}
	whole, frac, _ := strings.Cut(l.Max, ".")
	if len(whole) > MaxWholeDigits || len(frac) > MaxScale {
		return ctlErr("max has more than %d digits before or %d after the point", MaxWholeDigits, MaxScale)
	}
	units, ok := unitsOf(rat, false)
	if !ok || units <= 0 {
		return ctlErr("max is out of range")
	}
	l.max, l.units = rat, units
	if err := validateValueBasis(l.Value, l.Field, l.Tools, l.Schema); err != nil {
		return err
	}
	if l.Value == argrules.EventCostBasis && l.Symbols != nil {
		return ctlErr("a limit with value %q cannot list symbols", argrules.EventCostBasis)
	}
	return l.validateSymbols()
}

// validateValueBasis checks the "value" key of a spending limit or an "ask me"
// rule. Empty is the old meaning and always passes. Otherwise it must be
// argrules.OrderCostBasis, the field must be dollar_amount, and every tool
// must be an order tool, so no other tool and no other field can be counted
// this way (options stay off: nothing here values their price, legs or
// quantity).
//
// With argrules.EventCostBasis the field must be dollar_amount and schema must
// name a registered value schema; the tools may be any tools (the schema, not
// a tool name, says how an order is read). schema is refused with any other
// value.
func validateValueBasis(value, field string, tools []string, schema string) error {
	if value == argrules.EventCostBasis {
		if field != OrderCostField {
			return ctlErr("a limit with value %q must have field %q", argrules.EventCostBasis, OrderCostField)
		}
		return validateSchema(schema)
	}
	if schema != "" {
		return ctlErr("schema is only written with value %q", argrules.EventCostBasis)
	}
	if value == "" {
		return nil
	}
	if value != argrules.OrderCostBasis {
		return ctlErr("value must be %q", argrules.OrderCostBasis)
	}
	if field != OrderCostField {
		return ctlErr("a limit with value %q must have field %q", argrules.OrderCostBasis, OrderCostField)
	}
	for _, t := range tools {
		if !argrules.IsOrderTool(t) {
			return ctlErr("value %q can only count %s and %s, not %q", argrules.OrderCostBasis, toolEquityOrder, toolCryptoOrder, clip(t))
		}
	}
	return nil
}

// OrderCostField is the only field a limit or rule with value order_max_cost
// may name. It is the field the old reading of the same limit would sum.
const OrderCostField = "dollar_amount"

// ValidBudgetID reports whether id has the shape of a budget id: 24
// characters of [a-z0-9].
func ValidBudgetID(id string) bool {
	if len(id) != BudgetIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// validateSymbols checks the symbol list against the tools the limit covers.
func (l *SpendLimit) validateSymbols() error {
	if l.Symbols == nil {
		return nil
	}
	if len(l.Symbols) == 0 || len(l.Symbols) > MaxSymbolsPerLimit {
		return ctlErr("symbols lists 1 to %d symbols", MaxSymbolsPerLimit)
	}
	for _, t := range l.Tools {
		if !SymbolCapTool(t) {
			return ctlErr("a symbol cap cannot name tool %q: symbols are only understood for %s and %s", clip(t), toolCryptoOrder, toolEquityOrder)
		}
	}
	for _, t := range l.Tools[1:] {
		if symbolKind(t) != symbolKind(l.Tools[0]) {
			return ctlErr("a symbol cap covers crypto tools or equity tools, not both")
		}
	}
	if l.Field == SymbolField {
		return ctlErr("a symbol cap cannot sum the symbol")
	}
	seen := map[string]bool{}
	for _, sym := range l.Symbols {
		for _, t := range l.Tools {
			canon, ok := CanonicalSymbol(t, sym)
			if !ok || canon != sym {
				return ctlErr("symbol %q is not in canonical form for %s", clip(sym), t)
			}
		}
		if seen[sym] {
			return ctlErr("a symbol is listed twice")
		}
		seen[sym] = true
	}
	sort.Strings(l.Symbols)
	return nil
}

func loadZone(name string) (*time.Location, error) {
	if len(name) > 64 || strings.ContainsAny(name, " \t\n\\") || name == "Local" || name == "UTC0" {
		return nil, ctlErr("tz is not an IANA zone name")
	}
	// An IANA name has a letter first; this keeps LoadLocation away from
	// file paths and the empty name (which means UTC).
	if c := name[0]; !(c >= 'A' && c <= 'Z') || strings.Contains(name, "..") || strings.HasPrefix(name, "/") {
		return nil, ctlErr("tz is not an IANA zone name")
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, ctlErr("tz is not an IANA zone name")
	}
	return loc, nil
}

// unitsOf converts an exact value to whole 10^-8 units. With ceil, a value
// with more fractional digits rounds up (an amount is never undercounted);
// without it, such a value is refused.
func unitsOf(r *big.Rat, ceil bool) (int64, bool) {
	scaled := new(big.Rat).Mul(r, new(big.Rat).SetInt64(unitsPerOne))
	q, rem := new(big.Int).QuoRem(scaled.Num(), scaled.Denom(), new(big.Int))
	if rem.Sign() != 0 {
		if !ceil {
			return 0, false
		}
		q.Add(q, big.NewInt(1))
	}
	if !q.IsInt64() {
		return 0, false
	}
	return q.Int64(), true
}

func clip(s string) string {
	if len(s) > 32 {
		return s[:32] + "..."
	}
	return s
}

// Marshal is the canonical document: limits in order, tools sorted, tz always
// written, keys in a fixed order. It is what a minting service acknowledges.
func Marshal(d *Doc) ([]byte, error) {
	if d == nil || d.empty() {
		return nil, ctlErr("no controls")
	}
	var b strings.Builder
	b.WriteString(`{"v":1`)
	if len(d.SpendLimits) > 0 {
		b.WriteString(`,"spend_limits":[`)
	}
	for i, l := range d.SpendLimits {
		cp := l
		cp.Tools = append([]string(nil), l.Tools...)
		if l.Symbols != nil {
			cp.Symbols = append([]string(nil), l.Symbols...)
		}
		if err := cp.validate(); err != nil {
			return nil, err
		}
		if i > 0 {
			b.WriteByte(',')
		}
		tools, _ := json.Marshal(cp.Tools)
		field, _ := json.Marshal(cp.Field)
		max, _ := json.Marshal(cp.Max)
		win, _ := json.Marshal(string(cp.Window))
		tz, _ := json.Marshal(cp.TZ)
		fmt.Fprintf(&b, `{"tools":%s,"field":%s,"max":%s,"window":%s,"tz":%s`, tools, field, max, win, tz)
		// New keys are written only when set, so a document without them is
		// byte for byte what it was before they existed.
		if cp.Budget != "" {
			bj, _ := json.Marshal(cp.Budget)
			fmt.Fprintf(&b, `,"budget":%s`, bj)
		}
		if cp.Symbols != nil {
			sj, _ := json.Marshal(cp.Symbols)
			fmt.Fprintf(&b, `,"symbols":%s`, sj)
		}
		if cp.Value != "" {
			vj, _ := json.Marshal(cp.Value)
			fmt.Fprintf(&b, `,"value":%s`, vj)
		}
		if cp.Schema != "" {
			sj, _ := json.Marshal(cp.Schema)
			fmt.Fprintf(&b, `,"schema":%s`, sj)
		}
		b.WriteByte('}')
	}
	if len(d.SpendLimits) > 0 {
		b.WriteString(`]`)
	}
	if len(d.Approvals) > 0 {
		b.WriteString(`,"approvals":[`)
		for i, a := range d.Approvals {
			cp := a
			cp.Tools = append([]string(nil), a.Tools...)
			if err := cp.validate(); err != nil {
				return nil, err
			}
			if i > 0 {
				b.WriteByte(',')
			}
			tools, _ := json.Marshal(cp.Tools)
			field, _ := json.Marshal(cp.Field)
			above, _ := json.Marshal(cp.Above)
			fmt.Fprintf(&b, `{"tools":%s,"field":%s,"above":%s`, tools, field, above)
			if cp.Value != "" {
				vj, _ := json.Marshal(cp.Value)
				fmt.Fprintf(&b, `,"value":%s`, vj)
			}
			if cp.Schema != "" {
				sj, _ := json.Marshal(cp.Schema)
				fmt.Fprintf(&b, `,"schema":%s`, sj)
			}
			b.WriteByte('}')
		}
		b.WriteString(`]`)
	}
	if err := marshalEventControls(&b, d); err != nil {
		return nil, err
	}
	b.WriteString(`}`)
	out := []byte(b.String())
	if len(out) > MaxDocBytes {
		return nil, ctlErr("document is larger than %d bytes", MaxDocBytes)
	}
	if _, err := ParseJSON(out); err != nil {
		return nil, err
	}
	return out, nil
}

// Canonical parses doc and returns its canonical form.
func Canonical(doc []byte) ([]byte, error) {
	d, err := ParseJSON(doc)
	if err != nil {
		return nil, err
	}
	return Marshal(d)
}

// ScopeValue is the scope caveat value that carries the controls. Each call
// draws a fresh nonce, so the same controls give a different word, and a
// different counter, every time.
func ScopeValue(d *Doc) (string, error) {
	doc, err := Marshal(d)
	if err != nil {
		return "", err
	}
	var n [16]byte
	if _, err := rand.Read(n[:]); err != nil {
		return "", fmt.Errorf("tool controls: no random nonce available: %w", err)
	}
	return scopePrefix + hex.EncodeToString(n[:]) + ":" + base64.RawURLEncoding.EncodeToString(doc), nil
}

// Caveat is the full caveat string, "scope = argrules:ctl:v1:...".
func Caveat(d *Doc) (string, error) {
	v, err := ScopeValue(d)
	if err != nil {
		return "", err
	}
	return "scope = " + v, nil
}

// empty reports whether the document holds no control.
func (d *Doc) empty() bool {
	return len(d.SpendLimits) == 0 && len(d.Approvals) == 0 && len(d.EventMarkets) == 0 && len(d.EventStakes) == 0
}

// countedAs is the few words that say what a value basis counts an order at.
func countedAs(value string) string {
	if value == argrules.EventCostBasis {
		return argrules.EventOrderCountedAs
	}
	return argrules.OrderCostCountedAs
}

// limitID names the counter of limit index i in the word value.
func limitID(value string, i int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s#%d", value, i)))
	return hex.EncodeToString(sum[:])[:24]
}

// ParseScopeValue decodes one control scope value. Every returned limit has
// its ID set.
func ParseScopeValue(value string) (*Doc, error) {
	if !strings.HasPrefix(value, scopePrefix) {
		return nil, ctlErr("unsupported controls version")
	}
	rest := strings.TrimPrefix(value, scopePrefix)
	nonce, enc, ok := strings.Cut(rest, ":")
	if !ok || len(nonce) != nonceHexLen {
		return nil, ctlErr("controls word has no nonce")
	}
	for i := 0; i < len(nonce); i++ {
		c := nonce[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return nil, ctlErr("controls word has no nonce")
		}
	}
	if len(enc) > base64.RawURLEncoding.EncodedLen(MaxDocBytes) {
		return nil, ctlErr("document is larger than %d bytes", MaxDocBytes)
	}
	doc, err := base64.RawURLEncoding.Strict().DecodeString(enc)
	if err != nil {
		return nil, ctlErr("controls payload is not base64url")
	}
	d, err := ParseJSON(doc)
	if err != nil {
		return nil, err
	}
	for i := range d.SpendLimits {
		d.SpendLimits[i].ID = limitID(value, i)
	}
	for i := range d.Approvals {
		d.Approvals[i].ID = limitID(value, 1000+i)
	}
	for i := range d.EventStakes {
		d.EventStakes[i].ID = limitID(value, 2000+i)
	}
	return d, nil
}

// Collect reads every control caveat on a token, in order, and returns its
// spending limits. A limit that names a tool the token's scope does not allow
// is kept: it is inert, because the tool cannot be called, and dropping it
// would let a child that narrowed its tool list lose a limit on a tool it
// still has. A mint checks tool names against the scope (see the gateway's
// MCPSpendLimitCaveats); a verifier does not.
//
// No limit Collect returns is Sealed: a caller that enforces limits uses
// CollectSealed.
func Collect(caveats []string) ([]SpendLimit, error) {
	return CollectSealed(caveats, 0)
}

// CollectSealed is Collect for a token whose first sealed caveats are covered
// by a valid budget_bind seal (macaroon.Service.BudgetSealedPrefix): a limit
// read from one of them is Sealed. A limit that names a shared budget counts
// against that budget only when it is Sealed. A holder can append caveats to a
// token offline but cannot write the seal, so a budget reference they add
// is never Sealed.
func CollectSealed(caveats []string, sealedPrefix int) ([]SpendLimit, error) {
	var all []SpendLimit
	n := 0
	for idx, caveat := range caveats {
		value, ok := strings.CutPrefix(caveat, "scope = ")
		if !ok || !argrules.IsControlScope(value) {
			continue
		}
		n++
		if n > MaxControlCaveats {
			return nil, ctlErr("more than %d control caveats", MaxControlCaveats)
		}
		d, err := ParseScopeValue(value)
		if err != nil {
			return nil, err
		}
		for i := range d.SpendLimits {
			d.SpendLimits[i].Sealed = idx < sealedPrefix
		}
		all = append(all, d.SpendLimits...)
		if len(all) > MaxSpendLimits {
			return nil, ctlErr("more than %d spending limits on one token", MaxSpendLimits)
		}
	}
	return all, nil
}

// HasControls reports whether any caveat is a control word, without parsing
// it. A word that does not parse still counts: it must be refused, not skipped.
func HasControls(caveats []string) bool {
	for _, c := range caveats {
		if v, ok := strings.CutPrefix(c, "scope = "); ok && argrules.IsControlScope(v) {
			return true
		}
	}
	return false
}

// FormatAmount writes an amount for a person. A field named for dollars
// ("dollar_amount", "usd") gets a $ sign; any other field is left as a plain
// number, since the unit is not known.
func FormatAmount(field, amount string) string {
	if SpendFieldUnit(field) == "USD" {
		return "$" + amount
	}
	return amount
}

// SpendFieldUnit is the unit already used to display the limit, or empty
// when a policy-defined numeric field has no known unit.
func SpendFieldUnit(field string) string {
	if IsDollarField(field) {
		return "USD"
	}
	return ""
}

// IsDollarField is the shared dollar-field vocabulary used by formatting and
// dollar-budget accounting, including legacy raw-field aliases.
func IsDollarField(field string) bool {
	f := strings.ToLower(field)
	return strings.Contains(f, "dollar") || strings.Contains(f, "usd")
}

func (w Window) phrase() string {
	if w == WindowWeek {
		return "a week"
	}
	return "a day"
}

// Today is "today" or "this week".
func (w Window) Today() string {
	if w == WindowWeek {
		return "this week"
	}
	return "today"
}

// Phrase is "a day" or "a week".
func (w Window) Phrase() string { return w.phrase() }

// Describe is the plain-words form shown to a token owner, one line per limit.
func Describe(limits []SpendLimit) []string {
	var out []string
	for _, l := range limits {
		line := fmt.Sprintf("%s: at most %s %s in total on %s",
			strings.Join(l.Tools, " and "), FormatAmount(l.Field, l.Max), l.Window.phrase(), l.Field)
		if l.Value != "" {
			line = fmt.Sprintf("%s: at most %s %s in total, counting each order at the most it can cost (%s)",
				strings.Join(l.Tools, " and "), FormatAmount(l.Field, l.Max), l.Window.phrase(), countedAs(l.Value))
		}
		if len(l.Symbols) > 0 {
			line += ", for " + strings.Join(l.Symbols, " and ") + " only"
		}
		if l.Budget != "" {
			// The budget's id and its owner's name are never written here:
			// agents read these lines.
			line += ", shared with your other agents"
		}
		if l.TZ != DefaultTimeZone {
			line += " (days start at midnight " + l.TZ + " time)"
		}
		out = append(out, line)
	}
	return out
}

// WindowBounds gives the window containing now: its id (stable text for the
// counter key), start, and end (exclusive). A day is a calendar day in the
// limit's zone; a week is an ISO week (Monday to Sunday) in that zone.
func (l SpendLimit) WindowBounds(now time.Time) (id string, start, end time.Time) {
	t := now.In(l.loc)
	y, m, d := t.Date()
	switch l.Window {
	case WindowWeek:
		off := (int(t.Weekday()) + 6) % 7 // Monday = 0
		start = time.Date(y, m, d-off, 0, 0, 0, 0, l.loc)
		end = time.Date(y, m, d-off+7, 0, 0, 0, 0, l.loc)
		iy, iw := start.ISOWeek()
		id = fmt.Sprintf("%04d-W%02d", iy, iw)
	default:
		start = time.Date(y, m, d, 0, 0, 0, 0, l.loc)
		end = time.Date(y, m, d+1, 0, 0, 0, 0, l.loc)
		id = fmt.Sprintf("%04d-%02d-%02d", y, int(m), d)
	}
	return id, start, end
}
