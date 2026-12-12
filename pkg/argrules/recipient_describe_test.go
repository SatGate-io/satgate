package argrules

import (
	"slices"
	"testing"
)

func TestRecipientOwnerLinesRound2(t *testing.T) {
	const (
		to    = `{"to":{"recipient_one_of":["ada@example.test"]}}`
		cc    = `{"cc":{"recipient_one_of":["ada@example.test"]}}`
		bcc   = `{"bcc":{"recipient_one_of":["ada@example.test"]}}`
		noTo  = `{"to":{"absent":true}}`
		noCC  = `{"cc":{"absent":true}}`
		noBCC = `{"bcc":{"absent":true}}`
	)
	rule := func(shapes string) string {
		return `{"tool":"send_email","shapes":[` + shapes + `]}`
	}
	for _, tc := range []struct {
		name  string
		rules string
		want  []string
	}{
		{"required", rule(to), []string{
			"send_email: allowed only when to is limited to your recipient list.",
		}},
		{"three-rules", rule(to) + "," + rule(cc+","+noCC) + "," + rule(noBCC+","+bcc), []string{
			"send_email: allowed only when to is limited to your recipient list.",
			"send_email: allowed only when cc is limited to your recipient list.",
			"send_email: allowed only when bcc is limited to your recipient list.",
		}},
		{"subject-and-to", rule(`{"subject":{"one_of":["weekly"]},"to":{"recipient_one_of":["ada@example.test"]}}`), []string{
			"send_email: allowed only when subject is weekly and to is limited to your recipient list.",
		}},
		{"recipient-sorts-first", rule(`{"cc":{"recipient_one_of":["ada@example.test"]},"subject":{"one_of":["weekly"]}}`), []string{
			"send_email: allowed only when subject is weekly and cc is limited to your recipient list.",
		}},
		{"unmatched-absence", rule(to + "," + noTo + "," + noCC), []string{
			"send_email: allowed only when to is limited to your recipient list; or when cc is not sent.",
		}},
		{"recipient-alternative-last", rule(noCC + "," + noTo + "," + to), []string{
			"send_email: allowed only when cc is not sent; or when to is limited to your recipient list.",
		}},
		// A recipient shape that also needs another condition does not cover the
		// field being left out, so the not-sent alternative stays on the line.
		{"conditional-recipient-keeps-absence", rule(noCC + `,{"cc":{"recipient_one_of":["ada@example.test"]},"subject":{"one_of":["weekly"]}}`), []string{
			"send_email: allowed only when cc is not sent; or when subject is weekly and cc is limited to your recipient list.",
		}},
		{"absence-with-second-condition-kept", rule(bcc + `,{"bcc":{"absent":true},"subject":{"one_of":["weekly"]}}`), []string{
			"send_email: allowed only when bcc is limited to your recipient list; or when bcc is not sent and subject is weekly.",
		}},
		{"plain-recipient-covers-absence", rule(noCC + "," + cc + `,{"cc":{"recipient_one_of":["ada@example.test"]},"subject":{"one_of":["weekly"]}}`), []string{
			"send_email: allowed only when cc is limited to your recipient list; or when subject is weekly and cc is limited to your recipient list.",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rules := recipientRules(t, tc.rules)
			agent := AgentLines(rules)
			if got := Describe(rules); !slices.Equal(got, tc.want) {
				t.Errorf("owner lines:\n got %q\nwant %q", got, tc.want)
			}
			if got := AgentLines(rules); !slices.Equal(got, agent) {
				t.Errorf("describing owner lines changed agent lines:\n got %q\nwant %q", got, agent)
			}
		})
	}
}
