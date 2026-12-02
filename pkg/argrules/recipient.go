package argrules

import (
	"bytes"
	"encoding/json"
	"strings"
)

const (
	maxRecipientList  = 128
	maxCallRecipients = 50
)

func parseRecipients(raw json.RawMessage) ([]string, error) {
	var elements []json.RawMessage
	if err := json.Unmarshal(raw, &elements); err != nil || len(elements) == 0 || len(elements) > maxRecipientList {
		return nil, ErrInvalid
	}
	seen := make(map[string]struct{}, len(elements))
	list := make([]string, 0, len(elements))
	for _, element := range elements {
		address, ok := jsonString(element) // requires a raw JSON string, not null
		if !ok {
			return nil, ErrInvalid
		}
		key, ok := recipientKey(address)
		if !ok {
			return nil, ErrInvalid
		}
		if _, duplicate := seen[key]; duplicate {
			return nil, ErrInvalid
		}
		seen[key] = struct{}{}
		list = append(list, address)
	}
	return list, nil
}

// recipientKey validates a bare mailbox in the rule's ASCII subset. The
// comparison folds only the domain: case and plus tags in the local part
// remain significant. The key is never used to rewrite a call or document.
func recipientKey(address string) (string, bool) {
	local, domain, hasAt := strings.Cut(address, "@")
	if !hasAt || len(address) > 254 || len(local) == 0 || len(local) > 64 {
		return "", false
	}
	for run := range strings.SplitSeq(local, ".") {
		if run == "" {
			return "", false
		}
		for i := 0; i < len(run); i++ {
			b := run[i]
			if !recipientAlnum(b) && b != '_' && b != '-' && b != '+' {
				return "", false
			}
		}
	}
	if !strings.Contains(domain, ".") {
		return "", false
	}
	for label := range strings.SplitSeq(domain, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", false
		}
		for i := 0; i < len(label); i++ {
			if b := label[i]; !recipientAlnum(b) && b != '-' {
				return "", false
			}
		}
	}
	return local + "@" + asciiLower(domain), true
}

func recipientAlnum(b byte) bool {
	return 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9'
}

func recipientsHold(list []string, raw []byte) bool {
	keys := make(map[string]struct{}, len(list))
	for _, address := range list {
		key, ok := recipientKey(address)
		if !ok {
			return false
		}
		keys[key] = struct{}{}
	}
	matches := func(address string) bool {
		key, valid := recipientKey(address)
		_, allowed := keys[key]
		return valid && allowed
	}
	if len(raw) == 0 || raw[0] != '[' {
		address, ok := jsonString(raw)
		return ok && matches(address)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil { // [
		return false
	}
	count := 0
	for dec.More() {
		if count == maxCallRecipients {
			return false
		}
		element, err := dec.Token()
		address, ok := element.(string)
		if err != nil || !ok || !matches(address) {
			return false
		}
		count++
	}
	// Check has already parsed the full JSON value from params.arguments.
	return count > 0
}
