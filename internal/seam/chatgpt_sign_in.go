package seam

// CauseChatGPTSignInAgain is the cause of a ChatGPT sign-in OpenAI has ended: only
// the person signing in again brings the account back. ChatGPTSignInAgainMessage
// says so wherever it is met: in the chat, the model list and the account line.
const (
	CauseChatGPTSignInAgain   = "siwc_sign_in_again"
	ChatGPTSignInAgainMessage = "ChatGPT ended this account's sign-in. Sign in again: Admin > Providers, this account, Continue with ChatGPT. Its chats and settings stay."
)
