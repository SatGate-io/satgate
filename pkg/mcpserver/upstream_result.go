package mcpserver

import (
	"bytes"
	"encoding/binary"
	"hash/maphash"
	"sort"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// upstreamReplyEnvelope inspects outer names and the exact version member.
// payload is either "result" or "error", and the other member must be absent.
// ParseMessage has already validated the JSON. Batches are not passed here with
// completeness evidence, even if an item in the batch is an object. The
// caller owns msg and must not use it after this check (see uniqueWideReply).
func upstreamReplyEnvelope(msg []byte, payload string) bool {
	const space = " \t\n\r"
	msg = bytes.TrimLeft(msg, space)
	if len(msg) == 0 || msg[0] != '{' {
		return false
	}

	// A fixed-size index handles ordinary envelopes without copying. The
	// table stores offsets rather than copies of keys or values. Hash equality
	// is only a hint: decoded names are always compared on a hash match.
	type entry struct {
		hash uint64
		pos  int
	}
	var index [256]entry
	var hash maphash.Hash
	var wide bool
	var version, foundPayload bool
	first := len(msg) - len(bytes.TrimLeft(msg[1:], space))
	for pos := first; msg[pos] != '}'; {
		end := endUpstreamString(msg[pos:])
		key := replyName(msg[pos+1 : pos+end-1])
		field, exact := responseReplyField(key)
		switch field {
		case "jsonrpc":
			colon := bytes.TrimLeft(msg[pos+end:], space)
			value := bytes.TrimLeft(colon[1:], space)
			if !exact || value[0] != '"' || !equalReplyNames(replyNameAt(value), replyName("2.0"), false) {
				return false
			}
			version = true
		case "result", "error":
			if !exact || field != payload {
				return false
			}
			foundPayload = true
		case "id":
			if !exact {
				return false
			}
		}
		if wide {
			pos = nextReplyMember(msg, pos, end)
			continue
		}

		hash.Reset()
		var encoded [utf8.UTFMax]byte
		for name := key; len(name) > 0; {
			r, rest := name.next()
			_, _ = hash.Write(utf8.AppendRune(encoded[:0], foldReplyName(r)))
			name = rest
		}
		sum := hash.Sum64()
		for i := 0; i < len(index); i++ {
			slot := &index[(sum+uint64(i))%uint64(len(index))]
			if slot.pos == 0 {
				*slot = entry{hash: sum, pos: pos}
				break
			}
			if slot.hash == sum && equalReplyNames(key, replyNameAt(msg[slot.pos:]), true) {
				return false
			}
			if i == len(index)-1 {
				wide = true
			}
		}
		pos = nextReplyMember(msg, pos, end)
	}
	return version && foundPayload && (!wide || uniqueWideReply(msg, first))
}

// The read loop has finished with the original transport bytes, and the
// decoder owns its copies of the result, ID and other response fields. For
// very wide objects, reuse the input buffer rather than grow the index or
// repeatedly scan values. Keep just the names at the tail and sort offsets
// in the freed prefix. An opening quote, colon, value and comma supply four
// free bytes per name (the opening brace covers the last comma).
func uniqueWideReply(msg []byte, first int) bool {
	var packed, count int
	for pos := first; msg[pos] != '}'; {
		end := endUpstreamString(msg[pos:])
		next := nextReplyMember(msg, pos, end)
		packed += copy(msg[packed:], msg[pos+1:pos+end])
		count++
		pos = next
	}
	start := len(msg) - packed
	copy(msg[start:], msg[:packed])
	keys := wideReplyNames{offsets: msg[:4*count], names: msg[start-1:]}
	for i, pos := 0, 0; i < count; i++ {
		keys.set(i, uint32(pos))
		pos += len(keys.name(i)) + 1
	}
	sort.Sort(keys)
	for i := 1; i < count; i++ {
		if equalReplyNames(keys.name(i-1), keys.name(i), true) {
			return false
		}
	}
	return true
}

type wideReplyNames struct{ offsets, names []byte }

func (k wideReplyNames) Len() int { return len(k.offsets) / 4 }
func (k wideReplyNames) get(i int) uint32 {
	return binary.LittleEndian.Uint32(k.offsets[4*i:])
}
func (k wideReplyNames) set(i int, v uint32) {
	binary.LittleEndian.PutUint32(k.offsets[4*i:], v)
}
func (k wideReplyNames) Swap(i, j int) {
	a, b := k.get(i), k.get(j)
	k.set(i, b)
	k.set(j, a)
}
func (k wideReplyNames) name(i int) replyName {
	// The preceding byte stands in for the omitted opening quote; the
	// string scanner ignores its value. For the first key it is scratch.
	return replyNameAt(k.names[k.get(i):])
}
func (k wideReplyNames) Less(i, j int) bool {
	a, b := k.name(i), k.name(j)
	for len(a) != 0 && len(b) != 0 {
		x, xRest := a.next()
		y, yRest := b.next()
		if x, y = foldReplyName(x), foldReplyName(y); x != y {
			return x < y
		}
		a, b = xRest, yRest
	}
	return len(a) == 0 && len(b) != 0
}

func nextReplyMember(msg []byte, pos, keyEnd int) int {
	const space = " \t\n\r"
	value := bytes.TrimLeft(msg[pos+keyEnd:], space)[1:] // skip colon
	rest := value[scanUpstreamValue(value):]
	if rest[0] == ',' {
		rest = bytes.TrimLeft(rest[1:], space)
	}
	return len(msg) - len(rest)
}

type replyName []byte

func replyNameAt(b []byte) replyName { return replyName(b[1 : endUpstreamString(b)-1]) }

// responseReplyField matches the four JSON fields of Response as encoding/json
// does, without materializing the decoded or folded name. The separate ASCII
// fold below retains the duplicate-name rule for the whole envelope.
func responseReplyField(name replyName) (field string, exact bool) {
	if len(name) == 0 {
		return "", false
	}
	r, rest := name.next()
	switch foldJSONNameRune(r) {
	case 'J':
		field = "jsonrpc"
	case 'I':
		field = "id"
	case 'R':
		field = "result"
	case 'E':
		field = "error"
	default:
		return "", false
	}
	exact = r == rune(field[0])
	for i := 1; i < len(field); i++ {
		if len(rest) == 0 {
			return "", false
		}
		r, rest = rest.next()
		if foldJSONNameRune(r) != rune(field[i]-('a'-'A')) {
			return "", false
		}
		exact = exact && r == rune(field[i])
	}
	if len(rest) != 0 {
		return "", false
	}
	return field, exact
}

// Use the same representative of each SimpleFold orbit as encoding/json.
func foldJSONNameRune(r rune) rune {
	if r < utf8.RuneSelf {
		if 'a' <= r && r <= 'z' {
			return r - ('a' - 'A')
		}
		return r
	}
	for {
		next := unicode.SimpleFold(r)
		if next <= r {
			return next
		}
		r = next
	}
}

func foldReplyName(r rune) rune {
	if 'A' <= r && r <= 'Z' {
		return r + ('a' - 'A')
	}
	return r
}

func equalReplyNames(a, b replyName, fold bool) bool {
	for len(a) != 0 && len(b) != 0 {
		x, xRest := a.next()
		y, yRest := b.next()
		if fold {
			x, y = foldReplyName(x), foldReplyName(y)
		}
		if x != y {
			return false
		}
		a, b = xRest, yRest
	}
	return len(a) == 0 && len(b) == 0
}

// next decodes one rune of an already validated JSON string without allocating.
// Match encoding/json's replacement of malformed UTF-8 and lone surrogates.
func (name replyName) next() (rune, replyName) {
	if name[0] != '\\' {
		r, n := utf8.DecodeRune(name)
		return r, name[n:]
	}
	switch name[1] {
	case 'u':
		r := replyHexRune(name[2:6])
		name = name[6:]
		if utf16.IsSurrogate(r) {
			if len(name) >= 6 && name[0] == '\\' && name[1] == 'u' {
				if pair := utf16.DecodeRune(r, replyHexRune(name[2:6])); pair != utf8.RuneError {
					return pair, name[6:]
				}
			}
			r = utf8.RuneError
		}
		return r, name
	case 'b':
		return '\b', name[2:]
	case 'f':
		return '\f', name[2:]
	case 'n':
		return '\n', name[2:]
	case 'r':
		return '\r', name[2:]
	case 't':
		return '\t', name[2:]
	default: // quotation mark, backslash or slash
		return rune(name[1]), name[2:]
	}
}

func replyHexRune(b []byte) rune {
	var v rune
	for _, c := range b {
		v <<= 4
		if c <= '9' {
			v += rune(c - '0')
		} else {
			v += rune((c | 0x20) - 'a' + 10)
		}
	}
	return v
}
