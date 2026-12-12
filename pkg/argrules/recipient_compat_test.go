package argrules

import (
	"errors"
	"strings"
	"testing"

	"github.com/satgate-io/satgate/pkg/argrules/internal/releasedv3"
)

// Run the same rejection assertion against the starting main parser in the
// scratch worktree; keep it here against the already-vendored older parser.
func TestRecipientListOldReader(t *testing.T) {
	doc := []byte(`{"v":1,"rules":[{"tool":"send-email","shapes":[{"to":{"recipient_one_of":["ada@example.test"]}}]}]}`)
	rules, err := releasedv3.ParseJSON(doc)
	if rules != nil || !errors.Is(err, releasedv3.ErrInvalid) || !strings.Contains(err.Error(), `unknown condition "recipient_one_of"`) {
		t.Fatal("old reader did not refuse the unknown recipient condition")
	}
}
