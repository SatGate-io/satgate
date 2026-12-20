package argrules

import (
	"slices"
	"testing"
)

// These snapshots pin the complete owner and agent lines from the round 1 head.
func TestLegacyRuleLinesSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name  string
		rules string
		owner []string
		agent []string // nil means the agent lines match the owner lines
	}{
		{"one-of", `{"tool":"route","shapes":[{"mode":{"one_of":["fast","safe"]}}]}`,
			[]string{"route: allowed only when mode is fast or safe"},
			[]string{"route: allowed only when mode is one of the 2 values this token allows"}},
		{"folded-one-of", `{"tool":"fetch","shapes":[{"method":{"one_of":["GET"],"ascii_case_insensitive":true}}]}`,
			[]string{"fetch: allowed only when method is GET (any letter case)"}, nil},
		{"hidden-one-of", `{"tool":"compose","shapes":[{"label":{"one_of":["two words","three words"]}}]}`,
			[]string{"compose: allowed only when label is two words or three words"},
			[]string{"compose: allowed only when label is one of the 2 values this token allows"}},
		{"absent-alternative", `{"tool":"compose","shapes":[{"format":{"absent":true}},{"format":{"one_of":["text"]}}]}`,
			[]string{"compose: allowed only when format is not sent; or when format is text"},
			[]string{"compose: allowed only when format is not sent; or when format is one of the 1 values this token allows"}},
		{"decimal-range", `{"tool":"measure","shapes":[{"size":{"min":"1.25","max":"5.5"}}]}`,
			[]string{"measure: allowed only when size is between 1.25 and 5.5"}, nil},
		{"url", `{"tool":"fetch","shapes":[{"target":{"url":{"hosts":["api.example.test"],"path_prefixes":["/v1"],"path_suffixes":["/query"]}}}]}`,
			[]string{"fetch: allowed only when target is an https address on api.example.test with a path starting /v1 with a path ending /query"},
			[]string{"fetch: allowed only when target is an https address on api.example.test with a path this token allows"}},
		{"order-cost", `{"tool":"place_equity_order","shapes":[{"order":{"max_cost":"10"}}]}`,
			[]string{"place_equity_order: allowed only when order cost is at most 10"},
			[]string{"place_equity_order: allowed only when the order's cost is at most 10 (dollar_amount, or quantity times limit_price for a day limit order of shares)"}},
		{"event-order", `{"tool":"place_event_order","shapes":[{"event_order":{"schema":"closingprice_v1","max_cost":"1","max_contracts":"10"}}]}`,
			[]string{"place_event_order: allowed only when event contract order (value schema closingprice_v1) costs at most 1 and is at most 10 contracts"},
			[]string{"place_event_order: allowed only when the event contract order costs at most 1 and is at most 10 contracts (contracts times the price per contract, or 1 per contract when the order has no price)"}},
		{"multiple-rules-and-conditions", `{"tool":"measure","shapes":[{"units":{"one_of":["metric"]},"size":{"max":"7"}}]},{"tool":"measure","shapes":[{"depth":{"min":"2"}},{"depth":{"absent":true}}]}`,
			[]string{"measure: allowed only when size is at most 7 and units is metric", "measure: allowed only when depth is at least 2; or when depth is not sent"},
			[]string{"measure: allowed only when size is at most 7 and units is one of the 1 values this token allows", "measure: allowed only when depth is at least 2; or when depth is not sent"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rules, err := ParseJSON([]byte(`{"v":1,"rules":[` + tc.rules + `]}`))
			if err != nil {
				t.Fatal(err)
			}
			wantAgent := tc.agent
			if wantAgent == nil {
				wantAgent = tc.owner
			}
			owner, agent := Describe(rules), AgentLines(rules)
			if !slices.Equal(owner, tc.owner) {
				t.Errorf("owner lines:\n got %q\nwant %q", owner, tc.owner)
			}
			if !slices.Equal(agent, wantAgent) {
				t.Errorf("agent lines:\n got %q\nwant %q", agent, wantAgent)
			}
			t.Logf("snapshot %s: owner=%q agent=%q", tc.name, owner, agent)
		})
	}
}
