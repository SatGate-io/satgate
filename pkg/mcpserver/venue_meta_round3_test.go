package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

type venueMetaFixture struct{ name, input, want string }

func TestVenueMetaGuardWalksRetainedValues(t *testing.T) {
	checkVenueMetaFixtures(t, []venueMetaFixture{
		{"vendor", `{"_meta":{"vendor":{"_meta":{"satgate_x":1, "keep":1.50}},"satgate_tail":2,"satgate_end":3 }}`, `{"_meta":{"vendor":{"_meta":{ "keep":1.50}} }}`},
		{"vendor structured", `{"structuredContent":{"_meta":{"vendor":{"_meta":{"satgate_x":1, "keep":1.50}},"satgate_tail":2,"satgate_end":3 }}}`, `{"structuredContent":{"_meta":{"vendor":{"_meta":{ "keep":1.50}} }}}`},
		{"list", `{"_meta":{"list":[{"_meta":{"satgate_x":1}},"fake \"_meta\":{", "ends with \\", "escaped \\\"quote",{"_meta":{"satgate_y":2}}]}}`, `{"_meta":{"list":[{"_meta":{}},"fake \"_meta\":{", "ends with \\", "escaped \\\"quote",{"_meta":{}}]}}`},
		{"list structured", `{"structuredContent":{"_meta":{"list":[{"_meta":{"satgate_x":1}},"fake \"_meta\":{", "ends with \\", "escaped \\\"quote",{"_meta":{"satgate_y":2}}]}}}`, `{"structuredContent":{"_meta":{"list":[{"_meta":{}},"fake \"_meta\":{", "ends with \\", "escaped \\\"quote",{"_meta":{}}]}}}`},
		{"member named _meta", `{"_meta":{"_meta":{"satgate_x":1},"\u005fmeta":{"satgate_x":2}}}`, `{"_meta":{"_meta":{},"\u005fmeta":{}}}`},
		{"member named _meta structured", `{"structuredContent":{"_meta":{"_meta":{"satgate_x":1},"\u005fmeta":{"satgate_x":2}}}}`, `{"structuredContent":{"_meta":{"_meta":{},"\u005fmeta":{}}}}`},
		{"array metadata", `{"_meta":[{"_meta":{"satgate_refusal":1, "keep":true},"satgate_refusal":2}]}`, `{"_meta":[{"_meta":{ "keep":true},"satgate_refusal":2}]}`},
		{"array metadata structured", `{"structuredContent":{"_meta":[{"_meta":{"satgate_refusal":1, "keep":true},"satgate_refusal":2}]}}`, `{"structuredContent":{"_meta":[{"_meta":{ "keep":true},"satgate_refusal":2}]}}`},
		{"string metadata", `{"_meta":"\"satgate_x\" and {\"_meta\":{\"satgate_x\":1}}"}`, `{"_meta":"\"satgate_x\" and {\"_meta\":{\"satgate_x\":1}}"}`},
		{"string metadata structured", `{"structuredContent":{"_meta":"\"satgate_x\" and {\"_meta\":{\"satgate_x\":1}}"}}`, `{"structuredContent":{"_meta":"\"satgate_x\" and {\"_meta\":{\"satgate_x\":1}}"}}`},
		{"deep mixed", `{"_meta":[{"_meta":{"a":[[ {"b":[{"\u005fme\u0074a":{"satgate\u005fx":null, "z":1e+999}}]} ]]}}]}`, `{"_meta":[{"_meta":{"a":[[ {"b":[{"\u005fme\u0074a":{ "z":1e+999}}]} ]]}}]}`},
		{"deep mixed structured", `{"structuredContent":{"_meta":[{"_meta":{"a":[[ {"b":[{"\u005fme\u0074a":{"satgate\u005fx":null, "z":1e+999}}]} ]]}}]}}`, `{"structuredContent":{"_meta":[{"_meta":{"a":[[ {"b":[{"\u005fme\u0074a":{ "z":1e+999}}]} ]]}}]}}`},
	})
}

func TestVenueMetaGuardPreservesCRSeparatorBytes(t *testing.T) {
	checkVenueMetaFixtures(t, []venueMetaFixture{
		{"CR first", "{\"_meta\":{\r\"satgate_x\"\r:\r1\r,\r\"k\":2\r}}", "{\"_meta\":{\r\r\"k\":2\r}}"},
		{"CR middle", "{\"_meta\":{\"a\":0\r,\r\"satgate_x\"\r:\r1\r,\r\"k\":2\r}}", "{\"_meta\":{\"a\":0\r,\r\r\"k\":2\r}}"},
		{"CR last", "{\"_meta\":{\"a\":0\r,\r\"satgate_x\"\r:\r1\r}}", "{\"_meta\":{\"a\":0\r\r}}"},
		{"CR only", "{\"_meta\":{\r\"satgate_x\"\r:\r1\r}}", "{\"_meta\":{\r\r}}"},
		{"mixed first", "{\"_meta\":{ \t\r\n\"satgate_x\"\r \t\n:1 \t\r\n,\n\r\t \"k\":2}}", "{\"_meta\":{ \t\r\n\n\r\t \"k\":2}}"},
		{"mixed middle", "{\"_meta\":{\"a\":0 \t\r\n,\r \t\n\"satgate_x\" :1 \t\r\n,\n\r\t \"k\":2}}", "{\"_meta\":{\"a\":0 \t\r\n,\r \t\n\n\r\t \"k\":2}}"},
		{"mixed last", "{\"_meta\":{\"a\":0 \t\r\n,\r \t\n\"satgate_x\" :1\n\r\t }}", "{\"_meta\":{\"a\":0 \t\r\n\n\r\t }}"},
		{"mixed only", "{\"_meta\":{ \t\r\n\"satgate_x\"\r:\t1\n\r\t }}", "{\"_meta\":{ \t\r\n\n\r\t }}"},
	})
}

func checkVenueMetaFixtures(t *testing.T, fixtures []venueMetaFixture) {
	t.Helper()
	for _, tc := range fixtures {
		t.Run(tc.name, func(t *testing.T) {
			raw := json.RawMessage(tc.input)
			if !json.Valid(raw) {
				t.Fatal("invalid test fixture")
			}
			t.Run("strip", func(t *testing.T) {
				g := venueMetaGuard{}
				checkVenueMetaResult(t, g.strip(raw), tc.want)
			})
			t.Run("tools_call", func(t *testing.T) {
				_, p := newStreamableHandler(t, 100)
				p.SetUpstreamRouter(bindingTestRouter{result: raw})
				got := bindingTestRequest(t, p, context.Background(), MethodToolsCall, `{"name":"echo"}`).Result
				checkVenueMetaResult(t, got, tc.want)
			})
		})
	}
}

func checkVenueMetaResult(t *testing.T, got json.RawMessage, want string) {
	t.Helper()
	if string(got) != want {
		t.Errorf("result = %q\nwant     %q", got, want)
	}
	if !json.Valid(got) {
		t.Fatal("result is not valid JSON")
	}
	// Use a token walk so repeated names cannot hide a surviving key. Strings
	// are never interpreted as encoded JSON. Decoder.More is safe after Valid.
	d := json.NewDecoder(bytes.NewReader(got))
	d.UseNumber()
	var walk func(bool)
	walk = func(meta bool) {
		tok, _ := d.Token()
		switch tok {
		case json.Delim('{'):
			for d.More() {
				key, _ := d.Token()
				name := key.(string)
				if meta && strings.HasPrefix(name, "satgate_") {
					t.Errorf("retained reserved metadata key %q", name)
				}
				walk(name == "_meta")
			}
			_, _ = d.Token()
		case json.Delim('['):
			for d.More() {
				walk(false)
			}
			_, _ = d.Token()
		}
	}
	walk(false)
}

func TestVenueMetaGuardDepthBoundary(t *testing.T) {
	// Decode measures the depth of each formerly opaque subtree on its own.
	// At its limit the sibling cut still applies; above it the guard returns
	// the entire input unchanged. Neither is deep enough to exhaust the stack.
	for _, tc := range []struct {
		name  string
		depth int
		strip bool
	}{{"at decode limit", 10000, true}, {"past decode limit", 10001, false}, {"at wire limit", 9997, true}} {
		t.Run(tc.name, func(t *testing.T) {
			// Marker text forces the retained walk without introducing a cut.
			arrays := strings.Repeat("[", tc.depth-1) + `["_meta is text"]` + strings.Repeat("]", tc.depth-1)
			input := `{"_meta":{"k":` + arrays + `,"satgate_x":1}}`
			want := input
			if tc.strip {
				want = `{"_meta":{"k":` + arrays + `}}`
			}
			g := venueMetaGuard{}
			if string(g.strip(json.RawMessage(input))) != want {
				t.Fatal("guard changed its behavior at the Decode depth boundary")
			}
			wire := `{"jsonrpc":"2.0","id":1,"result":` + input + `}`
			if _, _, err := ParseMessage([]byte(wire)); (err == nil) != (tc.depth == 9997) {
				t.Fatalf("unexpected wire depth result: %v", err)
			}
			if tc.depth == 9997 {
				_, p := newStreamableHandler(t, 100)
				p.SetUpstreamRouter(bindingTestRouter{result: json.RawMessage(input)})
				if got := bindingTestRequest(t, p, context.Background(), MethodToolsCall, `{"name":"echo"}`).Result; string(got) != want {
					t.Fatal("dispatch changed the result at the wire depth limit")
				}
			}
		})
	}
}

func BenchmarkVenueMetaGuardLargeRetained(b *testing.B) {
	for _, tc := range []struct{ name, value string }{
		{"string", `"` + strings.Repeat("x", 4<<20) + `"`},
		{"array", `[` + strings.Repeat(`{"data":"01234567890123456789","n":1.50},`, 110000) + `null]`},
		{"nested_meta", `{"_meta":{"satgate_x":1},"data":"` + strings.Repeat("x", 4<<20) + `"}`},
		{"nested_meta_in_array", `[` + strings.Repeat(`{"data":"01234567890123456789","n":1.50},`, 110000) + `{"_meta":{"satgate_x":1}}]`},
	} {
		b.Run(tc.name, func(b *testing.B) {
			raw := json.RawMessage(`{"_meta":{"keep":` + tc.value + `,"satgate_x":1}}`)
			b.SetBytes(int64(len(raw)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				g := venueMetaGuard{}
				g.strip(raw)
			}
		})
	}
}
