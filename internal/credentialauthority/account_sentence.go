package credentialauthority

import "github.com/jeffpierce/gormlin/internal/diag"

// AccountLabels says what the person calls an account in Admin > Providers.
type AccountLabels func(accountID string) string

// Name is the account's label, or its id when no label is known.
func (l AccountLabels) Name(accountID string) string {
	if l != nil {
		if label := l(accountID); label != "" {
			return label
		}
	}
	return accountID
}

// KeyUnreadableSentence is what the person is told when the API key saved
// for an account cannot be opened. The error log that adds the row and the
// successful read or replacement that withdraws it both take it from here.
func KeyUnreadableSentence(account string) string {
	return "Enter the API key for \"" + account + "\" again in Admin > Providers. Gormlin cannot read the key it saved for that account."
}

// ClaudeSignInEndedSentence is what the person is told when a request finds
// the Claude sign-in of an account expired or refused for good.
func ClaudeSignInEndedSentence(account string) string {
	return "Sign in again in Claude Code for \"" + account + "\", then send your message again. Its sign-in has expired, so requests through that account fail."
}

// KeysTold and ClaudeTold remember what each source was last told, so the
// code that sees the problem over can withdraw the same sentence.
var (
	KeysTold   diag.Told
	ClaudeTold diag.Told
)
