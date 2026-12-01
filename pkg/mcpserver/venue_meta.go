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
	// Escaped names still need a decoded comparison.
	if !bytes.Contains(raw, []byte(`_meta`)) && !bytes.Contains(raw, []byte(`\u`)) {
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

// Walk JSON once and copy only on a change. Using offsets rather than a map
// preserves repeated fields and the spelling of every retained JSON value.
type venueMetaScan struct {
	raw     json.RawMessage
	d       *json.Decoder
	guard   *venueMetaGuard
	cuts    []venueMetaCut
	removed int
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
			if key == "_meta" {
				err = s.meta()
			} else {
				err = s.value()
			}
			if err != nil {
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
	// Unlike protocol objects, retained metadata values are opaque. Decode
	// only their size, not their contents into Go values.
	var size bindingJSONSize
	at := s.memberStart(int(s.d.InputOffset()))
	if at == len(s.raw) || s.raw[at] != '{' {
		return s.d.Decode(&size)
	}
	if _, err := s.d.Token(); err != nil {
		return err
	}
	open := int(s.d.InputOffset())
	kept, leading := false, false
	for s.d.More() {
		before := int(s.d.InputOffset())
		key, err := s.d.Token()
		if err != nil {
			return err
		}
		if err := s.d.Decode(&size); err != nil {
			return err
		}
		if name := key.(string); strings.HasPrefix(name, "satgate_") {
			if s.guard.keys == nil {
				s.guard.keys = make(map[string]struct{})
			}
			s.guard.keys[name] = struct{}{}
			if kept {
				s.cut(before, int(s.d.InputOffset())) // include the preceding comma
			} else {
				leading = true
			}
		} else if !kept {
			if leading {
				s.cut(open, s.memberStart(before)) // include the comma before the first retained key
			}
			kept = true
		}
	}
	if leading && !kept {
		s.cut(open, int(s.d.InputOffset()))
	}
	_, err := s.d.Token()
	return err
}

func (s *venueMetaScan) cut(start, end int) {
	s.cuts = append(s.cuts, venueMetaCut{start, end})
	s.removed += end - start
}

func (s *venueMetaScan) memberStart(at int) int {
	for ; at < len(s.raw); at++ {
		switch s.raw[at] {
		case ' ', '\t', '\r', '\n', ':', ',':
		default:
			return at
		}
	}
	return at
}
