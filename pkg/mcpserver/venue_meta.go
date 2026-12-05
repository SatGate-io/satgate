package mcpserver

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"

	"github.com/rs/zerolog/log"
)

// venueMetaGuard is scoped to one forwarded response (or one aggregate list).
// It must run before any SatGate-owned fields are attached to that response.
type venueMetaGuard struct {
	keys map[string]struct{}
}

func (g *venueMetaGuard) logRemoval() {
	if len(g.keys) == 0 {
		return
	}
	keys := make([]string, 0, len(g.keys))
	for key := range g.keys {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	log.Debug().Strs("keys", keys).Msg("removed reserved venue MCP metadata")
}

func guardVenueResponse(resp *Response) *Response {
	g := venueMetaGuard{}
	out := *resp
	out.Result = g.strip(resp.Result)
	if resp.Error != nil {
		rpcError := *resp.Error
		rpcError.Data = g.strip(rpcError.Data)
		out.Error = &rpcError
	}
	g.logRemoval()
	return &out
}

type venueMetaCut struct{ start, end int }

func (g *venueMetaGuard) strip(raw json.RawMessage) json.RawMessage {
	if !mayHaveVenueMeta(raw) {
		return raw
	}
	s := venueMetaScan{raw: raw, d: json.NewDecoder(bytes.NewReader(raw)), guard: g}
	s.d.UseNumber()
	if err := s.value(); err != nil || len(s.cuts) == 0 {
		return raw
	}
	out := make(json.RawMessage, 0, len(raw)-s.removed)
	last := 0
	for _, cut := range s.cuts {
		out = append(out, raw[last:cut.start]...)
		last = cut.end
	}
	return append(out, raw[last:]...)
}

func mayHaveVenueMeta(raw []byte) bool {
	// Escaped names still need a decoded comparison.
	return bytes.Contains(raw, []byte(`_meta`)) || bytes.Contains(raw, []byte(`\u`))
}

// Walk JSON and copy only on a change. Using offsets rather than a map
// preserves repeated fields and the spelling of every retained JSON value.
type venueMetaScan struct {
	raw     json.RawMessage
	d       *json.Decoder
	guard   *venueMetaGuard
	cuts    []venueMetaCut
	removed int
}

func (s *venueMetaScan) offset() int {
	return int(s.d.InputOffset())
}

func (s *venueMetaScan) memberValue(name string) error {
	if name == "_meta" {
		return s.meta()
	}
	return s.value()
}

// Decode at the same boundaries as the original opaque reads. This preserves
// encoding/json's syntax and nesting limits for those values. Only containers
// that might hold a _meta key need a second walk; do not recheck their children.
func (s *venueMetaScan) retainedValue(name string) error {
	var size bindingJSONSize
	if err := s.d.Decode(&size); err != nil {
		return err
	}
	end := s.offset()
	start := end - int(size)
	raw := s.raw[start:end]
	meta := name == "_meta" && raw[0] == '{'
	if meta || (raw[0] == '{' || raw[0] == '[') && mayHaveVenueMeta(raw) {
		s.checkedValue(start, meta, true)
	}
	return nil
}

// checkedValue advances over a value already validated by Decode. It keeps
// offsets in the original answer and needs no tokens for scalars or ordinary
// keys. walk is false inside dropped values, so their nested cuts cannot overlap.
func (s *venueMetaScan) checkedValue(at int, meta, walk bool) int {
	switch s.raw[at] {
	case '{':
		var members venueMetaMembers
		for at = s.skipSpace(at + 1); s.raw[at] != '}'; at = s.skipSpace(at + 1) {
			start := at
			keyEnd := s.stringEnd(at)
			var name string
			if walk {
				key := s.raw[at+1 : keyEnd-1]
				switch {
				case bytes.Equal(key, []byte(`_meta`)):
					name = "_meta"
				case bytes.Contains(key, []byte(`\u`)), meta && bytes.HasPrefix(key, []byte(`satgate_`)):
					// Decode already validated the key. Unquote escaped
					// names and match Token's invalid UTF-8 replacement.
					_ = json.Unmarshal(s.raw[at:keyEnd], &name)
				}
			}
			drop := meta && strings.HasPrefix(name, "satgate_")
			child := s.memberStart(keyEnd)
			end := s.checkedValue(child, name == "_meta" && s.raw[child] == '{', walk && !drop)
			at = s.skipSpace(end)
			if drop {
				members.remove(s, name, start, end, at)
			} else if meta {
				members.keep(s, at)
			}
			if s.raw[at] == '}' {
				break
			}
		}
	case '[':
		for at = s.skipSpace(at + 1); s.raw[at] != ']'; at = s.skipSpace(at + 1) {
			at = s.skipSpace(s.checkedValue(at, false, walk))
			if s.raw[at] == ']' {
				break
			}
		}
	case '"':
		return s.stringEnd(at)
	default:
		for ; at < len(s.raw); at++ {
			switch s.raw[at] {
			case ' ', '	', '\r', '\n', ',', '}', ']':
				return at
			}
		}
		return at
	}
	return at + 1
}

// Within validated JSON a quote closes a string iff the run of backslashes
// immediately before it is even. IndexByte skips large unescaped chunks.
func (s *venueMetaScan) stringEnd(at int) int {
	for start := at + 1; ; {
		quote := start + bytes.IndexByte(s.raw[start:], '"')
		firstSlash := quote
		for firstSlash > at && s.raw[firstSlash-1] == '\\' {
			firstSlash--
		}
		if (quote-firstSlash)%2 == 0 {
			return quote + 1
		}
		start = quote + 1
	}
}

func (s *venueMetaScan) value() error {
	tok, err := s.d.Token()
	if err != nil {
		return err
	}
	switch tok {
	case json.Delim('{'):
		for s.d.More() {
			key, err := s.d.Token()
			if err != nil {
				return err
			}
			if err := s.memberValue(key.(string)); err != nil {
				return err
			}
		}
	case json.Delim('['):
		for s.d.More() {
			if err := s.value(); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = s.d.Token()
	return err
}

func (s *venueMetaScan) meta() error {
	at := s.memberStart(s.offset())
	if at == len(s.raw) || s.raw[at] != '{' {
		return s.retainedValue("")
	}
	if _, err := s.d.Token(); err != nil {
		return err
	}
	var members venueMetaMembers
	for s.d.More() {
		before := s.offset()
		key, err := s.d.Token()
		if err != nil {
			return err
		}
		name := key.(string)
		if !strings.HasPrefix(name, "satgate_") {
			if err := s.retainedValue(name); err != nil {
				return err
			}
			members.keep(s, s.skipSpace(s.offset()))
			continue
		}
		// A discarded subtree only needs to be consumed, not walked.
		var size bindingJSONSize
		if err := s.d.Decode(&size); err != nil {
			return err
		}
		end := s.offset()
		members.remove(s, name, before, end, s.skipSpace(end))
	}
	_, err := s.d.Token()
	return err
}

type venueMetaMembers struct{ lastKeptSeparator, keptCuts, keptBytes int }

func (m *venueMetaMembers) keep(s *venueMetaScan, after int) {
	*m = venueMetaMembers{after, len(s.cuts), s.removed}
}

func (m *venueMetaMembers) remove(s *venueMetaScan, name string, before, end, after int) {
	if s.guard.keys == nil {
		s.guard.keys = make(map[string]struct{})
	}
	s.guard.keys[name] = struct{}{}
	switch {
	case after < len(s.raw) && s.raw[after] == ',':
		s.cut(s.memberStart(before), after+1)
	case m.lastKeptSeparator != 0:
		// Reaching the end in a removed run leaves its first comma
		// behind. Replace the run's cuts with one cut from that comma.
		s.cuts, s.removed = s.cuts[:m.keptCuts], m.keptBytes
		s.cut(m.lastKeptSeparator, end)
	default:
		s.cut(s.memberStart(before), end)
	}
}

func (s *venueMetaScan) cut(start, end int) {
	s.cuts = append(s.cuts, venueMetaCut{start, end})
	s.removed += end - start
}

func (s *venueMetaScan) memberStart(at int) int {
	at = s.skipSpace(at)
	if at < len(s.raw) && (s.raw[at] == ':' || s.raw[at] == ',') {
		return s.skipSpace(at + 1)
	}
	return at
}

func (s *venueMetaScan) skipSpace(at int) int {
	for ; at < len(s.raw); at++ {
		switch s.raw[at] {
		case ' ', '	', '\r', '\n':
		default:
			return at
		}
	}
	return at
}
