package main

import (
	"encoding/hex"
	"encoding/json"
	"testing"
)

// TestPublishedVectors runs NIST's own cases; testdata/README.md names them.
// They have a context of their own, where a receipt has the empty one.
func TestPublishedVectors(t *testing.T) {
	for _, name := range names[1:] {
		var cases []struct {
			ID                              int  `json:"tcId"`
			Passed                          bool `json:"testPassed"`
			PK, Message, Context, Signature string
		}
		must(t, json.Unmarshal(fixture(t, "acvp-"+name+".json"), &cases))
		accepted := 0
		for _, c := range cases {
			raw := func(text string) []byte {
				b, err := hex.DecodeString(text)
				must(t, err)
				return b
			}
			if c.Passed {
				accepted++
			}
			if got := algorithms[name].verify(raw(c.PK), raw(c.Message), raw(c.Signature), string(raw(c.Context))); got != c.Passed {
				t.Errorf("%s case %d: %v", name, c.ID, got)
			}
		}
		if accepted < 2 || len(cases)-accepted < 3 {
			t.Errorf("%s: %d accepted of %d", name, accepted, len(cases))
		}
	}
}
