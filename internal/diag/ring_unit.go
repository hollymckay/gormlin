package diag

import (
	"encoding/json"
	"strings"
)

// causeMembers are the members a unit event's cause group writes as text
// (causeGroup); an imported "cause.*" key outside them is not kept, since a
// file this process did not write may carry anything under that prefix.
var causeMembers = map[string]bool{"code": true, "source": true, "type": true,
	"phase": true, "retryability": true, "detail": true}

// importedKey says an attribute read back from a log file may be kept: not
// a time, level or message, not a credential or body key, and, under
// "cause.", only a canonical member.
func importedKey(key string) bool {
	switch key {
	case "time", "level", "msg":
		return false
	}
	if sensitiveKey(key) || bodyKey(key) {
		return false
	}
	if member, isCause := strings.CutPrefix(key, "cause."); isCause {
		return causeMembers[member]
	}
	return true
}

// nestedCauseAttrs reads a JSON-line record's nested cause object into the
// dotted keys a live row gets from its group ("cause.detail"). Only the
// canonical string members are kept. It reports false when raw is not an
// object, which leaves a legacy flat "cause" string to the caller.
func nestedCauseAttrs(dst map[string]string, raw json.RawMessage) bool {
	var members map[string]json.RawMessage
	if json.Unmarshal(raw, &members) != nil {
		return false
	}
	for k, v := range members {
		var text string
		key := "cause." + k
		if !importedKey(key) || json.Unmarshal(v, &text) != nil {
			continue
		}
		dst[key] = importedValue(key, text)
	}
	return true
}

// importedValue is an attribute read back from a log file, bounded for the
// ring. A cause ("cause", "cause.*", "error") is scrubbed with the
// operator-summary rules first, on a pre-cut that leaves no partial token, so
// the clip can never leave a fragment the scrub would have caught whole.
func importedValue(key, text string) string {
	if key == "cause" || key == "error" || strings.HasPrefix(key, "cause.") {
		text, _ = RedactOperatorSummary(closeOpenEncodedString(preCut(text, 8*MaxDiagnosticValue)))
	}
	return bound(text, MaxDiagnosticValue)
}
