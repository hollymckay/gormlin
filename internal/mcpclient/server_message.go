package mcpclient

import (
	"regexp"
	"strings"

	"github.com/jeffpierce/gormlin/internal/diag"
)

// serverMessageLimit bounds, in characters, a server's own words in an error.
const serverMessageLimit = 600

var (
	// A header that carries a credential, by name, wherever it is written.
	credentialHeader = regexp.MustCompile(`(?i)authorization|\b(?:set-)?cookies?\b|api[-_]?key|\bx-(?:[a-z0-9]+-)*(?:api|key|token|auth|secret)\b|[a-z0-9]-(?:token|secret|password|signature|credential|session|auth|jwt|(?:access|account|functions|private|secret|signing|subscription)-key)`)
	// A URL with a user part, a query or a fragment, with or without its
	// scheme, its slashes possibly JSON-escaped, or a query on its own
	// ("host/file?sig=...").
	credentialURL = regexp.MustCompile(`(?:\\*/){2}\S*[@?#]|[?&][^\s?&=]+=`)
	lineBreak     = regexp.MustCompile(`\s*[\r\n]\s*`)
)

// whyWithheld is the one rule for a server's message: it reaches the agent
// whole, or not at all when this returns a reason. Redaction replaces the
// values it recognises and can leave the rest of a credential standing (a
// second cookie, the next line of a key, a signed URL), so a message with
// anything to redact is not repaired but left out. The text is also read with
// its line breaks taken out, as a wrapped key is only then a key.
func whyWithheld(message string) string {
	for _, text := range []string{message, lineBreak.ReplaceAllString(message, "")} {
		safe, _ := diag.RedactText(text)
		switch {
		case safe != text, strings.Contains(text, sessionIDMarker): // the session id is already scrubbed
			return "credential"
		case credentialHeader.MatchString(text):
			return "credential_header"
		case credentialURL.MatchString(text):
			return "url"
		}
	}
	return ""
}
