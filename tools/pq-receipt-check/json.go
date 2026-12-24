package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	jcs "github.com/cyberphone/json-canonicalization/go/src/webpki.org/jsoncanonicalizer"
)

// refusal is a reason to refuse an input. It never quotes the input.
type refusal string

func (r refusal) Error() string { return string(r) }

const (
	errJSON     refusal = "not a strict JSON object"
	errTooLarge refusal = "too large"
	errTooDeep  refusal = "nested too deeply"
	errRepeated refusal = "a member is written twice"
	errNumber   refusal = "a number is outside the exact range"

	maxDepth   = 34 // a receipt may be 32 deep, and a pack puts it two levels down
	maxInteger = 1<<53 - 1
)

type object = map[string]any

// decodeObject reads one JSON object. encoding/json alone would keep the last
// of two members with one name and would replace broken text silently.
func decodeObject(raw []byte, limit int) (object, error) {
	if len(raw) > limit {
		return nil, errTooLarge
	}
	if !utf8.Valid(raw) || !validSurrogates(raw) {
		return nil, errJSON
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	v, err := readValue(d, 0)
	if err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errJSON
	}
	o, ok := v.(object)
	if !ok {
		return nil, errJSON
	}
	return o, nil
}

func readValue(d *json.Decoder, depth int) (any, error) {
	token, err := d.Token()
	if err != nil {
		return nil, errJSON
	}
	switch t := token.(type) {
	case json.Delim:
		if depth >= maxDepth {
			return nil, errTooDeep
		}
		if t == '{' {
			return readMembers(d, depth)
		}
		list := []any{}
		for d.More() {
			v, err := readValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
		if _, err := d.Token(); err != nil {
			return nil, errJSON
		}
		return list, nil
	case json.Number:
		if !strings.ContainsAny(t.String(), ".eE") {
			if i, err := t.Int64(); err != nil || i < -maxInteger || i > maxInteger {
				return nil, errNumber
			}
		}
		if _, err := t.Float64(); err != nil {
			return nil, errNumber
		}
	}
	return token, nil
}

func readMembers(d *json.Decoder, depth int) (any, error) {
	members, seen := object{}, map[string]bool{}
	for d.More() {
		token, err := d.Token()
		name, ok := token.(string)
		if err != nil || !ok {
			return nil, errJSON
		}
		// Upper and lower case of a letter are one name.
		if key := strings.Map(foldRune, name); seen[key] {
			return nil, errRepeated
		} else {
			seen[key] = true
		}
		if members[name], err = readValue(d, depth+1); err != nil {
			return nil, err
		}
	}
	if _, err := d.Token(); err != nil {
		return nil, errJSON
	}
	return members, nil
}

// foldRune gives all case forms of a letter the same rune.
func foldRune(r rune) rune {
	least := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		least = min(least, f)
	}
	return least
}

// validSurrogates refuses half of a \uD83D\uDE00 pair, which encoding/json
// would replace with U+FFFD. The decoder checks the rest of the grammar.
func validSurrogates(raw []byte) bool {
	unit := func(at int) (uint64, bool) {
		if at+6 > len(raw) || raw[at] != '\\' || raw[at+1] != 'u' {
			return 0, false
		}
		v, err := strconv.ParseUint(string(raw[at+2:at+6]), 16, 16)
		return v, err == nil
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		high, ok := unit(i)
		if !ok {
			i++ // a short escape such as \n; the decoder refuses a broken \u
			continue
		}
		i += 5
		if high < 0xd800 || high > 0xdfff {
			continue
		}
		low, ok := unit(i + 1)
		if !ok || high > 0xdbff || low < 0xdc00 || low > 0xdfff {
			return false
		}
		i += 6
	}
	return true
}

// canonical gives the RFC 8785 bytes of a decoded object. The library's own
// Transform is not used: it looks through the members one by one for every new
// member, so a file with very many of them kept it busy for minutes.
func canonical(o object) ([]byte, error) {
	var out bytes.Buffer
	if err := writeValue(&out, o); err != nil {
		return nil, errJSON
	}
	return out.Bytes(), nil
}

func writeValue(out *bytes.Buffer, v any) error {
	switch t := v.(type) {
	case nil:
		out.WriteString("null")
	case bool:
		out.WriteString(strconv.FormatBool(t))
	case string:
		writeString(out, t)
	case json.Number:
		f, err := t.Float64()
		if err != nil {
			return err
		}
		text, err := jcs.NumberToJSON(f)
		if err != nil {
			return err
		}
		out.WriteString(text)
	case []any:
		out.WriteByte('[')
		for i, entry := range t {
			if i > 0 {
				out.WriteByte(',')
			}
			if err := writeValue(out, entry); err != nil {
				return err
			}
		}
		out.WriteByte(']')
	case object:
		type member struct {
			name  string
			units []uint16
		}
		members := make([]member, 0, len(t))
		for name := range t {
			members = append(members, member{name, utf16.Encode([]rune(name))})
		}
		// RFC 8785 sorts names by their UTF-16 code units.
		slices.SortFunc(members, func(a, b member) int { return slices.Compare(a.units, b.units) })
		out.WriteByte('{')
		for i, m := range members {
			if i > 0 {
				out.WriteByte(',')
			}
			writeString(out, m.name)
			out.WriteByte(':')
			if err := writeValue(out, t[m.name]); err != nil {
				return err
			}
		}
		out.WriteByte('}')
	default:
		return errJSON
	}
	return nil
}

// writeString escapes only what RFC 8785 escapes.
func writeString(out *bytes.Buffer, s string) {
	const short = "\b\t\n\f\r\"\\"
	out.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		if at := strings.IndexByte(short, c); at >= 0 {
			out.WriteByte('\\')
			out.WriteByte(`btnfr"\`[at])
		} else if c < 0x20 {
			fmt.Fprintf(out, `\u%04x`, c)
		} else {
			out.WriteByte(c)
		}
	}
	out.WriteByte('"')
}
