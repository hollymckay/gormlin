package anthropic

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/provider"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Anthropic rejects an over-long input with HTTP 400 invalid_request_error
// "prompt is too long" on every model, stating both numbers:
//
//	"prompt is too long: 208310 tokens > 200000 maximum"
//
// Models before Claude 4.5 (without the model-context-window-exceeded beta)
// also reject input plus max_tokens over the window:
//
//	"input length and `max_tokens` exceed context limit: 188240 + 21333 > 200000, ..."
//
// https://platform.claude.com/docs/en/build-with-claude/context-windows
//
// A growing conversation also reaches two per-request limits that are not
// tokens; both are recovered by the same compaction (the summary replaces the
// older turns and their media), except the last, where the large images are
// left out instead (internal/message/image_size_rejection.go):
//
//	413 request_too_large: the body is over 32 MB (Cloudflare may answer
//	    before the API, so the body is not required to be Anthropic's JSON).
//	400 "Too much media: 0 document pages + 102 images > 100" (600 on 1M
//	    models), and "... image dimensions exceed max allowed size for
//	    many-image requests: 2000 pixels" once a request carries many images.
//
// https://platform.claude.com/docs/en/api/errors#request-size-limits
var (
	promptTooLong     = regexp.MustCompile(`(?i)prompt is too long:\s*([0-9][0-9,]*) tokens\s*>\s*([0-9][0-9,]*) maximum`)
	manyImagePixels   = regexp.MustCompile(`(?i)many-image requests:\s*([0-9][0-9,]*) pixels`)
	inputPlusMaxLimit = regexp.MustCompile(`(?i)exceed context limit:\s*([0-9]+)\s*\+\s*([0-9]+)\s*>\s*([0-9]+)`)
)

// contextOverflow reads only the bounded error prefix; the provider message
// is matched and dropped, never logged or returned.
func (e *providerError) contextOverflow() (seam.ContextOverflow, bool) {
	if e != nil && e.status == http.StatusRequestEntityTooLarge {
		return seam.ContextOverflow{Provider: "anthropic", ProviderCode: "request_too_large", LimitKind: seam.OverflowKindRequestBytes}, true
	}
	if e == nil || e.status != http.StatusBadRequest {
		return seam.ContextOverflow{}, false
	}
	message := string(e.bodyPrefix)
	var body struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(e.bodyPrefix, &body) == nil {
		if body.Error.Type != "invalid_request_error" {
			return seam.ContextOverflow{}, false
		}
		message = body.Error.Message
	}
	lower := strings.ToLower(message)
	overflow := seam.ContextOverflow{Provider: "anthropic"}
	switch {
	case strings.Contains(lower, "prompt is too long"):
		overflow.ProviderCode = "prompt_too_long"
		overflow.RequestedTokens = provider.StatedTokens(message, promptTooLong)
		if match := promptTooLong.FindStringSubmatch(message); len(match) == 3 {
			overflow.LimitTokens = provider.StatedTokens(match[2], digitsOnly)
		}
	case strings.Contains(lower, "exceed context limit"):
		overflow.ProviderCode = "input_and_max_tokens_exceed_context_limit"
		if match := inputPlusMaxLimit.FindStringSubmatch(message); len(match) == 4 {
			input := provider.StatedTokens(match[1], digitsOnly)
			reply := provider.StatedTokens(match[2], digitsOnly)
			overflow.LimitTokens = provider.StatedTokens(match[3], digitsOnly)
			if input != nil && reply != nil {
				total := *input + *reply
				overflow.RequestedTokens = &total
			}
		}
	case strings.Contains(lower, "too much media"):
		overflow.ProviderCode, overflow.LimitKind = "too_much_media", seam.OverflowKindMediaCount
	case strings.Contains(lower, "max allowed size for many-image requests"):
		overflow.ProviderCode, overflow.LimitKind = "many_image_dimensions", seam.OverflowKindImageSize
	default:
		return seam.ContextOverflow{}, false
	}
	if overflow.LimitTokens != nil {
		overflow.LimitSource = seam.OverflowLimitFromError
	}
	return overflow, true
}

var digitsOnly = regexp.MustCompile(`^([0-9][0-9,]*)$`)

// rejectedOutcome is the non-2xx outcome. A classified context overflow
// carries the one typed seam error on Failure and in the error chain; every
// other rejection keeps the classifier-owned raw evidence path unchanged.
func rejectedOutcome(unit *diag.Unit, req seam.DispatchRequest, ev seam.Evidence, err error) (seam.DispatchOutcome, error) {
	out := seam.DispatchOutcome{Evidence: []seam.Evidence{ev}}
	var perr *providerError
	if !errors.As(err, &perr) {
		return out, err
	}
	overflow, ok := perr.contextOverflow()
	if !ok {
		return out, err
	}
	typed := provider.ContextOverflowError("anthropic.messages", "Anthropic", req.Binding.VendorModelID, overflow)
	typed.UnderlyingCause.ProviderStatus, typed.UnderlyingCause.ProviderRequestID = ev.ProviderStatus, ev.ProviderRequestID
	out.Evidence[0].ProviderErrorCode = overflow.ProviderCode
	out.Failure = &typed
	unit.Set("overflow.provider_code", overflow.ProviderCode)
	unit.Set("overflow.limit_kind", overflow.LimitKind)
	unit.Set("overflow.limit_pixels", countValue(provider.StatedTokens(string(perr.bodyPrefix), manyImagePixels)))
	unit.Set("overflow.limit_tokens", countValue(overflow.LimitTokens))
	unit.Set("overflow.requested_tokens", countValue(overflow.RequestedTokens))
	return out, errors.Join(typed, err)
}

func countValue(value *int64) any {
	if value == nil {
		return nil
	}
	return *value
}
