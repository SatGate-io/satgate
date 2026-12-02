package argrules

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

const recipientListFixture = `["ada@example.test","ops+alerts@EXAMPLE.test"]`

func recipientDocument(rules string) string { return `{"v":1,"rules":[` + rules + `]}` }

func recipientRule(shapes string) string {
	return `{"tool":"send-email","shapes":[` + shapes + `]}`
}

func recipientShape(field string) string {
	return `{"` + field + `":{"recipient_one_of":` + recipientListFixture + `}}`
}

func recipientRules(t *testing.T, rules string) []Rule {
	t.Helper()
	parsed, err := ParseJSON([]byte(recipientDocument(rules)))
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func recipientCheck(rules []Rule, args string) *Denial {
	return Check(rules, "send-email", json.RawMessage(`{"name":"send-email","arguments":`+args+`}`))
}

func TestRecipientListParse(t *testing.T) {
	const address = `"ada@example.test"`
	condition := func(list string) string { return `{"recipient_one_of":` + list + `}` }
	document := func(cond string) []byte {
		return []byte(recipientDocument(recipientRule(`{"to":` + cond + `}`)))
	}
	entries := make([]string, 129)
	for i := range entries {
		entries[i] = fmt.Sprintf(`"m%d@example.test"`, i)
	}
	list := func(n int) string { return "[" + strings.Join(entries[:n], ",") + "]" }
	bad := []struct{ name, cond string }{
		{"null-list", condition(`null`)},
		{"string-list", condition(address)},
		{"number-list", condition(`42`)},
		{"object-list", condition(`{}`)},
		{"boolean-list", condition(`true`)},
		{"empty-list", condition(`[]`)},
		{"too-many", condition(list(129))},
		{"null-element", condition(`[` + address + `,null]`)},
		{"number-element", condition(`[42]`)},
		{"boolean-element", condition(`[true]`)},
		{"object-element", condition(`[{}]`)},
		{"array-element", condition(`[[` + address + `]]`)},
		{"empty-element", condition(`[""]`)},
		{"invalid-address", condition(`["Ada <ada@example.test>"]`)},
		{"exact-duplicate", condition(`[` + address + `,` + address + `]`)},
		{"folded-domain-duplicate", condition(`[` + address + `,"ada@EXAMPLE.test"]`)},
		{"unknown-key", `{"recipients":[` + address + `]}`},
		{"unknown-sibling", `{"recipient_one_of":[` + address + `],"optional":true}`},
		{"flag-true", `{"recipient_one_of":[` + address + `],"ascii_case_insensitive":true}`},
		{"flag-false", `{"recipient_one_of":[` + address + `],"ascii_case_insensitive":false}`},
		{"another-kind", `{"recipient_one_of":[` + address + `],"absent":true}`},
		{"duplicate-key", `{"recipient_one_of":[` + address + `],"recipient_one_of":[` + address + `]}`},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			doc := document(tc.cond)
			if rules, err := ParseJSON(doc); rules != nil || !errors.Is(err, ErrInvalid) {
				t.Fatal("invalid condition was not refused")
			}
			scope := scopePrefix + strings.Repeat("0", nonceHexLen) + ":" + base64.RawURLEncoding.EncodeToString(doc)
			if rules, err := ParseScopeValue(scope); rules != nil || !errors.Is(err, ErrInvalid) {
				t.Fatal("verification accepted an invalid condition")
			}
		})
	}
	for _, tc := range []struct{ name, list string }{
		{"minimum", `[` + address + `]`},
		{"maximum", list(128)},
		{"order-and-spelling", `["ops+alerts@EXAMPLE.test","ada@example.test","Ada@Example.Test"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := document(condition(tc.list))
			rules, err := ParseJSON(doc)
			if err != nil {
				t.Fatal(err)
			}
			// Marshal sorts the document's outer keys, not the addresses.
			canonical, err := Marshal(rules)
			want := `{"rules":[{"shapes":[{"to":` + condition(tc.list) + `}],"tool":"send-email"}],"v":1}`
			if err != nil || string(canonical) != want {
				t.Fatal("marshal changed the recipient document")
			}
			scope, err := ScopeValue(rules)
			if err != nil {
				t.Fatal(err)
			}
			verified, err := ParseScopeValue(scope)
			if err != nil || !slices.Equal(verified[0].Shapes[0].Fields[0].RecipientOneOf, rules[0].Shapes[0].Fields[0].RecipientOneOf) {
				t.Fatal("verification changed the recipient list")
			}
		})
	}
	if _, err := Marshal([]Rule{{Tool: "send-email", Shapes: []Shape{{Fields: []Condition{{
		Field: "to", RecipientOneOf: []string{"ada@example.test"}, ASCIICaseInsensitive: true,
	}}}}}}); !errors.Is(err, ErrInvalid) {
		t.Fatal("marshal accepted a recipient condition with the one_of flag")
	}
}

func TestRecipientListAddress(t *testing.T) {
	local64 := strings.Repeat("l", 64)
	label63 := strings.Repeat("d", 63)
	longDomain := label63 + "." + label63 + "." + strings.Repeat("d", 48) + ".example.test"
	for _, tc := range []struct {
		name, address, key string
	}{
		{"bare", "a@example.test", "a@example.test"},
		{"deliberate-subset", "A_9+Tag.-b@0-9.Example.TEST", "A_9+Tag.-b@0-9.example.test"},
		{"byte-and-label-limits", local64 + "@" + longDomain, local64 + "@" + longDomain},
		{"total-too-long", local64 + "@d" + longDomain, ""},
		{"local-too-long", local64 + "l@example.test", ""},
		{"label-too-long", "a@d" + label63 + ".example.test", ""},
		{"no-at", "example.test", ""},
		{"extra-at", "a@b@example.test", ""},
		{"no-local", "@example.test", ""},
		{"no-domain", "a@", ""},
		{"one-label", "a@test", ""},
		{"leading-local-dot", ".a@example.test", ""},
		{"trailing-local-dot", "a.@example.test", ""},
		{"empty-local-run", "a..b@example.test", ""},
		{"leading-domain-dot", "a@.example.test", ""},
		{"final-dot", "a@example.test.", ""},
		{"empty-label", "a@example..test", ""},
		{"leading-hyphen", "a@-d.example.test", ""},
		{"trailing-hyphen", "a@d-.example.test", ""},
		{"invalid-domain-character", "a@d_.example.test", ""},
		{"invalid-local-character", "a!b@example.test", ""},
		{"display-name", "Ada <ada@example.test>", ""},
		{"quotes", `"ada"@example.test`, ""},
		{"comment", "ada(note)@example.test", ""},
		{"space", " ada@example.test", ""},
		{"newline", "ada@example.test\n", ""},
		{"comma", "ada,ops@example.test", ""},
		{"semicolon", "ada;ops@example.test", ""},
		{"non-ascii-local", "áda@example.test", ""},
		{"non-ascii-domain", "ada@é.example.test", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := recipientKey(tc.address); ok != (tc.key != "") || got != tc.key {
				t.Fatal("wrong address syntax or comparison key")
			}
		})
	}
}

func TestRecipientListCall(t *testing.T) {
	rules := recipientRules(t, recipientRule(recipientShape("to")))
	const a = `"ada@example.test"`
	const outside = `"outside@example.test"`
	array := func(n int) string { return "[" + strings.Repeat(a+",", n-1) + a + "]" }
	for _, tc := range []struct {
		name, value string
		allow       bool
	}{
		{"string", a, true},
		{"singleton", `[` + a + `]`, true},
		{"multi", recipientListFixture, true},
		{"domain-case", `"ada@EXAMPLE.TEST"`, true},
		{"local-case", `"ADA@example.test"`, false},
		{"plus-tag", `"ops+alerts@example.test"`, true},
		{"without-tag", `"ops@example.test"`, false},
		{"different-tag", `"ops+other@example.test"`, false},
		{"json-escapes", `"\u0061da\u0040example.test"`, true},
		{"50-elements", array(50), true},
		{"51-elements", array(51), false},
		{"missing", "", false},
		{"null", `null`, false},
		{"number", `12`, false},
		{"boolean", `false`, false},
		{"object", `{"address":` + a + `}`, false},
		{"empty-array", `[]`, false},
		{"nested-array", `[[` + a + `]]`, false},
		{"mixed-null", `[` + a + `,null]`, false},
		{"mixed-boolean", `[` + a + `,true]`, false},
		{"mixed-number", `[` + a + `,4]`, false},
		{"mixed-object", `[` + a + `,{}]`, false},
		{"mixed-array", `[` + a + `,[]]`, false},
		{"empty-string", `""`, false},
		{"blank-string", `"  "`, false},
		{"blank-element", `[` + a + `," "]`, false},
		{"display-name", `"Ada <ada@example.test>"`, false},
		{"no-trim", `" ada@example.test"`, false},
		{"no-comma-split", `"ada@example.test,ops+alerts@example.test"`, false},
		{"no-semicolon-split", `"ada@example.test;ops+alerts@example.test"`, false},
		{"outside-scalar", outside, false},
		{"outside-first", `[` + outside + `,` + a + `,` + a + `]`, false},
		{"outside-middle", `[` + a + `,` + outside + `,` + a + `]`, false},
		{"outside-last", `[` + a + `,` + a + `,` + outside + `]`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := `{}`
			if tc.value != "" {
				args = `{"to":` + tc.value + `}`
			}
			d := recipientCheck(rules, args)
			if (d == nil) != tc.allow {
				t.Fatalf("allowed = %t, want %t", d == nil, tc.allow)
			}
			if d != nil && (d.Field != "to" || !d.RecipientFailure || d.Reason != ReasonNoShape) {
				t.Fatal("wrong denial detail")
			}
		})
	}
}

func TestRecipientListOptional(t *testing.T) {
	// Deliberately put the absent alternative first for cc only.
	rules := recipientRules(t, strings.Join([]string{
		recipientRule(recipientShape("to")),
		recipientRule(`{"cc":{"absent":true}},` + recipientShape("cc")),
		recipientRule(recipientShape("bcc") + `,{"bcc":{"absent":true}}`),
	}, ","))
	for _, tc := range []struct{ name, args, field string }{
		{"omit-both", `{"to":["ada@example.test"]}`, ""},
		{"omit-cc", `{"to":"ada@example.test","bcc":["ada@example.test"]}`, ""},
		{"omit-bcc", `{"to":"ada@example.test","cc":"ada@example.test"}`, ""},
		{"all-present", `{"to":"ada@example.test","cc":"ada@example.test","bcc":"ada@example.test"}`, ""},
		{"to-required", `{"cc":["ada@example.test"]}`, "to"},
		{"null-cc", `{"to":"ada@example.test","cc":null}`, "cc"},
		{"null-bcc", `{"to":"ada@example.test","bcc":null}`, "bcc"},
		{"outside-cc", `{"to":"ada@example.test","cc":["outside@example.test"]}`, "cc"},
		{"outside-bcc", `{"to":"ada@example.test","cc":"ada@example.test","bcc":["ada@example.test","outside@example.test"]}`, "bcc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := recipientCheck(rules, tc.args)
			if tc.field == "" {
				if d != nil {
					t.Fatal("allowed call was refused")
				}
			} else if d == nil || d.Field != tc.field || !d.RecipientFailure {
				t.Fatal("expected a recipient denial on the indicated field")
			}
		})
	}
}

func TestRecipientListOneOf(t *testing.T) {
	rules := recipientRules(t, recipientRule(`{"to":{"one_of":["ada@example.test"]}}`))
	for _, tc := range []struct {
		name, raw string
		allow     bool
	}{
		{"string", `"ada@example.test"`, true},
		{"folded-domain", `"ada@EXAMPLE.TEST"`, false},
		{"singleton-array", `["ada@example.test"]`, false},
		{"array", recipientListFixture, false},
		{"null", `null`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := recipientCheck(rules, `{"to":`+tc.raw+`}`)
			if (d == nil) != tc.allow {
				t.Fatalf("one_of allowed = %t, want %t", d == nil, tc.allow)
			}
			if d != nil && (d.RecipientFailure || d.Allowed != "to must be one of the 1 values this token allows") {
				t.Fatal("legacy denial words changed")
			}
		})
	}
	canonical, err := Marshal(rules)
	if err != nil || string(canonical) != `{"rules":[{"shapes":[{"to":{"one_of":["ada@example.test"]}}],"tool":"send-email"}],"v":1}` {
		t.Fatal("one_of document changed")
	}
}

func TestRecipientListWording(t *testing.T) {
	rules := recipientRules(t, recipientRule(recipientShape("to"))+","+
		recipientRule(recipientShape("cc")+`,{"cc":{"absent":true}}`))
	cond := rules[0].Shapes[0].Fields[0]
	if got := describeCondition(cond); got != "to is limited to your recipient list." {
		t.Errorf("owner clause: %q", got)
	}
	if got := Describe(rules); !slices.Equal(got, []string{
		"send-email: allowed only when to is limited to your recipient list.",
		"send-email: allowed only when cc is limited to your recipient list; or when cc is not sent.",
	}) {
		t.Error("owner summary differs from approved wording")
	}
	if got := AgentLines(rules); !slices.Equal(got, []string{
		"send-email: allowed only when to is limited by this token",
		"send-email: allowed only when cc is limited by this token; or when cc is not sent",
	}) {
		t.Error("agent summary differs from approved wording")
	}
	if got := cond.AgentText(); got != "Every address in to must be on the owner's list. Nothing was sent." {
		t.Error("agent refusal differs from approved wording")
	}
}
