package mcpserver

import (
	"encoding/json"
	"errors"
	"math"
	"slices"
	"testing"
	"time"
	"unicode"
)

func TestUpstreamResultResponseNameOracle(t *testing.T) {
	fields := [...]string{"jsonrpc", "id", "result", "error"}
	names := make(map[string]bool)
	for _, field := range fields {
		for mask := 0; mask < 1<<len(field); mask++ {
			spelling := []byte(field)
			for i := range spelling {
				if mask&(1<<i) != 0 {
					spelling[i] -= 'a' - 'A'
				}
			}
			name := string(spelling)
			names[name] = true
			for i, r := range name {
				for other := unicode.SimpleFold(r); other != r; other = unicode.SimpleFold(other) {
					names[name[:i]+string(other)+name[i+1:]] = true
				}
				// Also try these at every position, including when the
				// rune looks like a letter but is not in its fold orbit.
				for _, other := range "ſKıİ" {
					names[name[:i]+string(other)+name[i+1:]] = true
				}
			}
		}
	}
	for _, name := range []string{"", "x", "version", "rpc", "json-rpc", "jsonrpcx", "i", "idx", "results", "errors", "result_", "result\n", "K", "K", "😀"} {
		names[name] = true
	}
	var ordered []string
	for name := range names {
		ordered = append(ordered, name)
	}
	slices.Sort(ordered)
	var keys []replyName
	for _, name := range ordered {
		key, err := json.Marshal(name)
		if err != nil {
			t.Fatal(err)
		}
		body := []byte(`{` + string(key) + `:"x"}`)
		var resp Response
		err = json.Unmarshal(body, &resp)
		if err != nil {
			// A binding to Error allocates the pointer and reports a type
			// error because "x" is not an RPCError object.
			var typeErr *json.UnmarshalTypeError
			if !errors.As(err, &typeErr) || typeErr.Field != "error" || resp.Error == nil {
				t.Fatalf("decoding %q: %v", name, err)
			}
		}
		filled := [...]bool{resp.JSONRPC == "x", string(resp.ID) == `"x"`, string(resp.Result) == `"x"`, resp.Error != nil}
		raw := replyName(key[1 : len(key)-1])
		keys = append(keys, raw)
		got, exact := responseReplyField(raw)
		for i, field := range fields {
			if (got == field) != filled[i] {
				t.Errorf("%q: matcher field %q, encoding/json binds to %q: %t", name, got, field, filled[i])
			}
		}
		if exact != (got != "" && name == got) {
			t.Errorf("%q: wrong exactness for field %q: %t", name, got, exact)
		}
	}
	// AllocsPerRun counts the whole process, so work that an earlier test left
	// running can add to a batch. A matcher that allocates does so in every
	// batch: the lowest count over a few tries is its own.
	allocs := testing.AllocsPerRun(1, func() { matchReplyFields(keys) })
	for try := 0; allocs != 0 && try < 100; try++ {
		time.Sleep(time.Millisecond)
		allocs = math.Min(allocs, testing.AllocsPerRun(1, func() { matchReplyFields(keys) }))
	}
	if allocs != 0 {
		t.Errorf("field matching allocated at least %v times in every batch", allocs)
	}
	t.Logf("compared %d names with encoding/json", len(keys))
}

func matchReplyFields(keys []replyName) {
	for _, key := range keys {
		responseReplyField(key)
	}
}

func TestUpstreamResultMemberBinding(t *testing.T) {
	const v = `{"id":1,"jsonrpc":"2.0",`
	cases := []resultReplyFixture{
		{name: "unicode-version-overwrites-wrong-exact", body: `{"id":1,"jsonrpc":"1.0","j\u017fonrpc":"2.0","result":1}`},
		{name: "unicode-version-without-exact", body: `{"id":1,"j\u017fonrpc":"2.0","result":1}`},
		{name: "id-alias-beside-exact", body: v + `"ID":1,"result":1}`},
		{name: "id-alias-without-exact", body: `{"ID":1,"jsonrpc":"2.0","result":1}`},
		{name: "error-title-alias", body: v + `"result":1,"Error":null}`},
		{name: "error-uppercase-alias", body: v + `"result":1,"ERROR":null}`},
		{name: "unicode-result-alias", body: v + `"result":1,"re\u017fult":2}`},
		{name: "exact", body: v + `"result":1}`, result: true},
	}
	for _, path := range []string{"json", "streamable-sse", "legacy-sse"} {
		for _, tc := range cases {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				resp, err := callResultReply(t, path, tc)
				if err != nil || resp == nil {
					t.Fatalf("missing upstream reply: %v", err)
				}
				if resp.UpstreamResultOnlyV2 != tc.result {
					t.Errorf("result-only provenance = %t, want %t", resp.UpstreamResultOnlyV2, tc.result)
				}
			})
		}
	}
}
