package argrules

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
)

func TestHeldPlainConditions(t *testing.T) {
	const (
		f = `"f":{"one_of":["x"]}`
		g = `"g":{"one_of":["x"]}`
	)
	rule := func(tool, shapes string) string {
		return fmt.Sprintf(`{"tool":%q,"shapes":[%s]}`, tool, shapes)
	}
	a := rule("A", `{`+f+`}`)
	for _, tc := range []struct {
		name, tool, field, rules, params string
		wantField, wantReason            string
	}{
		{"missing", "A", "f", a, `{"name":"A"}`, "", ""},
		{"listed", "A", "f", a, `{"name":"A","arguments":{"f":"x"}}`, "", ""},
		{"unlisted", "A", "f", a, `{"name":"A","arguments":{"f":"y"}}`, "", ""},
		{"same-shape", "A", "f", rule("A", `{`+f+`,`+g+`}`), `{"name":"A","arguments":{"g":"y"}}`, "g", ReasonNoShape},
		{"other-tool", "B", "f", a + `,` + rule("B", `{`+f+`}`), `{"name":"B"}`, "f", ReasonNoShape},
		{"tool-suffix", "A_more", "f", rule("A_more", `{`+f+`}`), `{"name":"A_more"}`, "f", ReasonNoShape},
		{"tool-case", "a", "f", rule("a", `{`+f+`}`), `{"name":"a"}`, "f", ReasonNoShape},
		{"field-case", "A", "f", rule("A", `{"F":{"one_of":["x"]}}`), `{"name":"A","arguments":{"F":"y"}}`, "F", ReasonNoShape},
		{"folded-value-list", "A", "f", rule("A", `{"f":{"one_of":["x"],"ascii_case_insensitive":true}}`), `{"name":"A"}`, "f", ReasonNoShape},
		{"absent", "A", "f", rule("A", `{"f":{"absent":true}}`), `{"name":"A","arguments":{"f":"x"}}`, "f", ReasonNoShape},
		{"numeric", "A", "f", rule("A", `{"f":{"max":"1"}}`), `{"name":"A","arguments":{"f":2}}`, "f", ReasonNoShape},
		{"order-cost", "place_equity_order", "order", rule("place_equity_order", `{"order":{"max_cost":"1"}}`), `{"name":"place_equity_order","arguments":{"side":"buy","type":"market","dollar_amount":"2"}}`, "order", ReasonNoShape},
		{"duplicate", "A", "f", a, `{"name":"A","arguments":{"nested":{"k":1,"k":2}}}`, "", ReasonArgsUnreadable},
		{"folded-field", "A", "f", a, `{"name":"A","arguments":{"F":"x"}}`, "", ReasonArgsUnreadable},
		{"unreadable", "A", "f", a, `{"name":"A","arguments":[]}`, "", ReasonArgsUnreadable},
		{"or-held-shape", "A", "f", rule("A", `{`+g+`},{`+f+`}`), `{"name":"A"}`, "", ""},
		{"or-other-shape", "A", "f", rule("A", `{`+f+`,"h":{"one_of":["x"]}},{`+g+`}`), `{"name":"A","arguments":{"g":"x"}}`, "", ""},
		{"closest-shape", "A", "f", rule("A", `{"h":{"one_of":["x"]}},{`+f+`,`+g+`}`), `{"name":"A"}`, "g", ReasonNoShape},
		{"and-deny", "A", "f", a + `,` + rule("A", `{`+g+`}`), `{"name":"A"}`, "g", ReasonNoShape},
		{"and-allow", "A", "f", a + `,` + rule("A", `{`+g+`}`), `{"name":"A","arguments":{"g":"x"}}`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rules, err := ParseJSON([]byte(`{"v":1,"rules":[` + tc.rules + `]}`))
			if err != nil {
				t.Fatal(err)
			}
			pair := ToolField{Tool: "A", Field: tc.field}
			if tc.name == "order-cost" {
				pair.Tool = tc.tool
			}
			params := json.RawMessage(tc.params)
			got := CheckWithOptions(rules, tc.tool, params, CheckOptions{HeldOneOf: []ToolField{{Tool: "unused", Field: "g"}, pair}})
			if tc.wantReason == "" {
				if got != nil {
					t.Fatalf("expected allow, got %+v", got)
				}
			} else if got == nil || got.Field != tc.wantField || got.Reason != tc.wantReason {
				t.Fatalf("got %+v; want denial field %q reason %q", got, tc.wantField, tc.wantReason)
			}
		})
	}
}

func TestEmptyHeldPlainConditions(t *testing.T) {
	assertDefaultArgumentCheck(t, Check)
	for _, pairs := range [][]ToolField{nil, {}} {
		assertDefaultArgumentCheck(t, func(rules []Rule, tool string, params json.RawMessage) *Denial {
			return CheckWithOptions(rules, tool, params, CheckOptions{HeldOneOf: pairs})
		})
	}
}

// These exact expectations also run against Check at the starting revision.
func assertDefaultArgumentCheck(t *testing.T, check func([]Rule, string, json.RawMessage) *Denial) {
	t.Helper()
	rules, err := ParseJSON([]byte(`{"v":1,"rules":[{"tool":"A","shapes":[{"f":{"one_of":["x"]}},{"g":{"max":"1"}}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	noShape := &Denial{Field: "f", Reason: ReasonNoShape, Allowed: "f must be one of the 1 values this token allows"}
	unreadable := &Denial{Reason: ReasonArgsUnreadable}
	for _, tc := range []struct {
		name, tool, params string
		want               *Denial
	}{
		{"listed", "A", `{"name":"A","arguments":{"f":"x"}}`, nil},
		{"unlisted", "A", `{"name":"A","arguments":{"f":"y"}}`, noShape},
		{"missing", "A", `{"name":"A"}`, noShape},
		{"alternate", "A", `{"name":"A","arguments":{"g":1}}`, nil},
		{"other-tool", "B", `{"name":"B","arguments":[]}`, nil},
		{"duplicate", "A", `{"name":"A","arguments":{"f":"x","f":"y"}}`, unreadable},
		{"folded", "A", `{"name":"A","arguments":{"F":"x"}}`, unreadable},
		{"unreadable", "A", `{"name":"A","arguments":9}`, unreadable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := check(rules, tc.tool, json.RawMessage(tc.params)); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v; want %+v", got, tc.want)
			}
		})
	}
}
