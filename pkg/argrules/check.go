package argrules

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

// DenialCode is the stable denial code for a call refused by argument rules.
const DenialCode = "TOOL_ARGUMENT_DENIED"

// ToolField names one tool and one field, both matched exactly.
type ToolField struct {
	Tool  string
	Field string
}

// CheckOptions controls argument-rule evaluation for a trusted host. Its zero
// value enforces every condition as written.
type CheckOptions struct {
	// HeldOneOf treats plain one_of conditions on these pairs as satisfied.
	// It does not change validation, rule documents, or the call arguments.
	HeldOneOf []ToolField
}

// Check applies rules to a tools/call. params is the exact params object the
// upstream will receive. It returns nil when the call may go on: either no
// rule names toolName, or every rule for toolName passes.
//
// When the token has rules, params must be valid UTF-8, an object with no
// repeated top-level key, and with no key that differs from
// "name" or "arguments" only by letter case (Go's decoder merges those; a strict
// upstream does not), and its name must equal toolName. When a rule names the
// tool, a repeated key at any depth is refused too. Any of these is a denial,
// so the values checked here are the values the upstream reads. Nothing is
// rewritten.
func Check(rules []Rule, toolName string, params json.RawMessage) *Denial {
	return CheckWithOptions(rules, toolName, params, CheckOptions{})
}

// CheckWithOptions is Check with an explicit, host-supplied condition option.
func CheckWithOptions(rules []Rule, toolName string, params json.RawMessage, opts CheckOptions) *Denial {
	if len(rules) == 0 {
		return nil
	}
	// A rule on a tool that runs scripts cannot be enforced (see RunsScripts).
	// Mint never produces one, so a token that carries one was built some other
	// way. It is not trusted at all: every call on it is refused, so the rule
	// can never look like a limit that is being applied.
	if ScriptToolRuleError(rules) != nil {
		return &Denial{Reason: ReasonScriptToolRule}
	}
	// The top level is read strictly whenever the token has any rule: the
	// tool name checked must be the tool name the upstream reads.
	if !utf8.Valid(params) {
		return &Denial{Reason: ReasonArgsUnreadable}
	}
	top, err := objectOf(params)
	if err != nil || hasDuplicateTopLevelKey(params) {
		return &Denial{Reason: ReasonArgsUnreadable}
	}
	for k := range top {
		if k != "name" && k != "arguments" && (strings.EqualFold(k, "name") || strings.EqualFold(k, "arguments")) {
			return &Denial{Reason: ReasonArgsUnreadable}
		}
	}
	var name string
	if raw, ok := top["name"]; !ok || json.Unmarshal(raw, &name) != nil || name != toolName {
		return &Denial{Reason: ReasonArgsUnreadable}
	}
	applies := false
	for _, r := range rules {
		if r.Tool == toolName {
			applies = true
			break
		}
	}
	if !applies {
		return nil
	}
	// A rule applies: refuse a repeated key at any depth, so the arguments
	// checked are the arguments the upstream reads.
	if err := checkJSONDuplicateKeys(params, maxCallJSONDepth); err != nil {
		return &Denial{Reason: ReasonArgsUnreadable}
	}
	var args map[string]json.RawMessage
	if raw, ok := top["arguments"]; ok {
		trimmed := bytes.TrimSpace(raw)
		if !bytes.Equal(trimmed, []byte("null")) {
			if args, err = objectOf(trimmed); err != nil {
				return &Denial{Reason: ReasonArgsUnreadable}
			}
		}
	}
	// A key that differs from a limited field only by letter case would be
	// the same field to an upstream that reads names case-insensitively.
	for _, rule := range rules {
		if rule.Tool != toolName {
			continue
		}
		for k := range args {
			if rule.hasFieldFoldedOnly(k) {
				return &Denial{Reason: ReasonArgsUnreadable}
			}
		}
	}
	// Every rule for the tool must pass.
	for _, rule := range rules {
		if rule.Tool != toolName {
			continue
		}
		if d := rule.check(args, opts.HeldOneOf...); d != nil {
			return d
		}
	}
	return nil
}

// hasDuplicateTopLevelKey reports a repeated key in the outermost object
// (nested values are skipped).
func hasDuplicateTopLevelKey(doc []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(doc))
	if _, err := dec.Token(); err != nil {
		return true
	}
	seen := map[string]struct{}{}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return true
		}
		key, ok := kt.(string)
		if !ok {
			return true
		}
		if _, dup := seen[key]; dup {
			return true
		}
		seen[key] = struct{}{}
		if err := skipJSONValue(dec); err != nil {
			return true
		}
	}
	return false
}

func skipJSONValue(dec *json.Decoder) error {
	var v json.RawMessage
	return dec.Decode(&v)
}

// check passes when at least one shape matches. On failure it names the
// first failing field (in the shape's own field-name order) of the shape that
// came closest, meaning the shape with the most conditions held. Every
// condition of every shape is evaluated, so a condition that fails early does
// not hide the ones after it. On a tie the earliest shape in rule order wins,
// except a recipient failure takes precedence over a failed absent alternative
// on the same field.
// The pass/deny verdict depends only on whether some shape has no failing
// condition; the count only picks which field is reported.
func (r Rule) check(args map[string]json.RawMessage, heldOneOf ...ToolField) *Denial {
	var best *Denial
	bestHeld := -1
	bestAbsent := false
	for _, shape := range r.Shapes {
		held := 0
		var failed string
		var allowed string
		var recipientFailure, absentFailure bool
		for _, cond := range shape.Fields {
			if len(heldOneOf) != 0 && cond.isPlainOneOf() && slices.Contains(heldOneOf, ToolField{Tool: r.Tool, Field: cond.Field}) {
				held++
				continue
			}
			if cond.EventOrder != nil {
				// The event contract cap values the whole call with the one
				// function every event control shares.
				ok, why := cond.eventOrderHolds(args)
				if ok {
					held++
					continue
				}
				if failed == "" {
					failed = cond.Field
					allowed = cond.AgentText() // from the rule, never the call
					if !why.Valued() {
						allowed += "; this order was not counted because " + string(why)
					}
				}
				continue
			}
			if cond.MaxCost != nil {
				// The order-cost cap values the whole call with the one
				// function every order-cost control shares. Its reason, when
				// the call cannot be valued, is one of its fixed phrases.
				ok, why := cond.orderCostHolds(r.Tool, args)
				if ok {
					held++
					continue
				}
				if failed == "" {
					failed = cond.Field
					allowed = cond.AgentText() // from the rule, never the call
					if !why.Valued() {
						allowed += "; this order was not counted because " + string(why)
					}
				}
				continue
			}
			if cond.holds(args) {
				held++
				continue
			}
			if failed == "" {
				failed = cond.Field
				allowed = cond.AgentText() // from the rule, never the call
				recipientFailure = cond.RecipientOneOf != nil
				absentFailure = cond.Absent
			}
		}
		if failed == "" {
			return nil
		}
		if held > bestHeld || (held == bestHeld && bestAbsent && recipientFailure && best.Field == failed) {
			bestHeld = held
			bestAbsent = absentFailure
			best = &Denial{Field: failed, Reason: ReasonNoShape, Allowed: allowed, RecipientFailure: recipientFailure}
		}
	}
	if best == nil {
		best = &Denial{Reason: ReasonNoShape}
	}
	return best
}

func (c Condition) isPlainOneOf() bool {
	// Parsed conditions carry just one kind. Also reject mixed conditions
	// here because Check accepts rules constructed by Go callers.
	return len(c.OneOf) != 0 && !c.ASCIICaseInsensitive && c.RecipientOneOf == nil &&
		c.Max == nil && c.Min == nil && c.URL == nil && !c.Absent && c.MaxCost == nil && c.EventOrder == nil
}

func (c Condition) holds(args map[string]json.RawMessage) bool {
	raw, present := args[c.Field]
	if c.Absent {
		return !present
	}
	if !present {
		return false
	}
	raw = bytes.TrimSpace(raw)
	switch {
	case c.OneOf != nil:
		s, ok := jsonString(raw)
		if !ok {
			return false
		}
		return oneOfMatches(c.OneOf, s, c.ASCIICaseInsensitive)
	case c.RecipientOneOf != nil:
		return recipientsHold(c.RecipientOneOf, raw)
	case c.URL != nil:
		s, ok := jsonString(raw)
		return ok && matchArgumentURL(s, c.URL)
	case c.Max != nil || c.Min != nil:
		d, ok := argumentDecimal(raw)
		if !ok {
			return false
		}
		if c.Max != nil && d.Cmp(c.Max) > 0 {
			return false
		}
		if c.Min != nil && d.Cmp(c.Min) < 0 {
			return false
		}
		return true
	}
	return false
}

func jsonString(raw []byte) (string, bool) {
	if len(raw) == 0 || raw[0] != '"' {
		return "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	return s, true
}

// argumentDecimal reads a JSON number by its literal text, or a JSON string
// holding a plain decimal. No float64 is involved.
func argumentDecimal(raw []byte) (*Decimal, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	var text string
	switch raw[0] {
	case '"':
		s, ok := jsonString(raw)
		if !ok {
			return nil, false
		}
		text = s
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		text = string(raw) // the literal as sent; the grammar check refuses 1e3
	default:
		return nil, false
	}
	d, err := ParseDecimal(text)
	if err != nil {
		return nil, false
	}
	return d, true
}

func oneOfMatches(list []string, v string, foldASCII bool) bool {
	if !foldASCII {
		return containsString(list, v)
	}
	for i := 0; i < len(v); i++ {
		if v[i] >= 0x80 {
			return false
		}
	}
	lv := asciiLower(v)
	for _, s := range list {
		if asciiLower(s) == lv {
			return true
		}
	}
	return false
}

// checkJSONDuplicateKeys walks doc once and fails on a repeated object key at
// any depth (keys compared after JSON unescaping), on nesting deeper than
// maxDepth, and on anything after the first value.
func checkJSONDuplicateKeys(doc []byte, maxDepth int) error {
	dec := json.NewDecoder(bytes.NewReader(doc))
	if err := walkJSONValue(dec, 0, maxDepth); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("extra data after the JSON value")
	}
	return nil
}

func walkJSONValue(dec *json.Decoder, depth, maxDepth int) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	if depth+1 > maxDepth {
		return errors.New("JSON nested too deeply")
	}
	switch delim {
	case '{':
		seen := map[string]struct{}{}
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := kt.(string)
			if !ok {
				return errors.New("bad object key")
			}
			if _, dup := seen[key]; dup {
				return fmt.Errorf("duplicate key")
			}
			seen[key] = struct{}{}
			if err := walkJSONValue(dec, depth+1, maxDepth); err != nil {
				return err
			}
		}
		_, err := dec.Token() // }
		return err
	case '[':
		for dec.More() {
			if err := walkJSONValue(dec, depth+1, maxDepth); err != nil {
				return err
			}
		}
		_, err := dec.Token() // ]
		return err
	}
	return nil
}

// hasFieldFoldedOnly reports whether key equals a field the rule limits when
// letter case is ignored, but not exactly.
func (r Rule) hasFieldFoldedOnly(key string) bool {
	for _, shape := range r.Shapes {
		for _, c := range shape.Fields {
			if c.MaxCost != nil || c.EventOrder != nil {
				// "order" is a name in the rule, not a call argument. The
				// arguments the cost is read from are checked, with their
				// own letter-case twins, by OrderMaxCost.
				continue
			}
			if c.Field != key && strings.EqualFold(c.Field, key) {
				return true
			}
		}
	}
	return false
}
