package provider

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
	"syscall"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// HTTPRetryFailure is the bounded evidence the message authority needs to
// decide whether an HTTP attempt may be repeated before any output is streamed.
type HTTPRetryFailure struct {
	Provider     string
	Status       int
	RequestID    string
	Cause        string
	RetryAfterMS *int64
}

// ClassifyHTTPRetry returns only the transient HTTP statuses authorized for
// same-route retry. The caller owns attempt limits, delay, visible status, and
// the stream output boundary; provider response text is deliberately ignored.
func ClassifyHTTPRetry(binding seam.BindingCoordinate, result seam.DispatchOutcome, err error, outputStarted bool) (HTTPRetryFailure, bool) {
	if err == nil || outputStarted {
		return HTTPRetryFailure{}, false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return HTTPRetryFailure{}, false
	}
	name, supported := httpProvider(string(binding.RouteTypeID))
	if !supported {
		return HTTPRetryFailure{}, false
	}
	for i := len(result.Evidence) - 1; i >= 0; i-- {
		evidence := result.Evidence[i]
		status, parseErr := strconv.Atoi(evidence.ProviderStatus)
		if parseErr == nil && retryableHTTPStatus(status) {
			return HTTPRetryFailure{Provider: name, Status: status, RequestID: evidence.ProviderRequestID,
				Cause: statusCause(status), RetryAfterMS: evidence.RetryAfterMS}, true
		}
		if parseErr == nil || !strings.HasPrefix(evidence.ProviderStatus, "transport_error:") {
			continue
		}
		kind := strings.TrimPrefix(evidence.ProviderStatus, "transport_error:")
		if retryableTransportKind(kind) {
			return HTTPRetryFailure{Provider: name, Cause: transportCause(kind), RequestID: evidence.ProviderRequestID}, true
		}
	}
	if retryableTransportError(err) {
		return HTTPRetryFailure{Provider: name, Cause: transportCause(transportKind(err))}, true
	}
	return HTTPRetryFailure{}, false
}

func retryableHTTPStatus(status int) bool {
	switch status {
	case 429, 500, 502, 503, 504, 529:
		return true
	default:
		return false
	}
}

func httpProvider(routeType string) (string, bool) {
	switch {
	case strings.HasPrefix(routeType, "RT-OPENAI-API-"), routeType == "RT-OPENAI-SUBSCRIPTION-RESPONSES":
		return "OpenAI", true
	case strings.HasPrefix(routeType, "RT-ANTHROPIC-"):
		return "Anthropic", true
	case strings.HasPrefix(routeType, "RT-OPENAI-COMPAT-"):
		return "OpenAI-compatible host", true
	case strings.HasPrefix(routeType, "RT-GEMINI-API-"):
		return "Gemini", true
	case strings.HasPrefix(routeType, "RT-OLLAMA-"):
		return "Ollama", true
	default:
		return "", false
	}
}

func retryableTransportError(err error) bool {
	var network net.Error
	if errors.As(err, &network) && network.Timeout() {
		return true
	}
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	// Include the common Unix and Winsock values without importing platform
	// specific syscall constants into this cross-platform package.
	switch uint64(errno) {
	case 32, 54, 103, 104, 10053, 10054, 10058:
		return true
	default:
		return false
	}
}

// TransportFailureStatus returns a closed evidence token for an eligible
// pre-response timeout or connection reset. Adapters that deliberately
// sanitize a transport error can retain retry evidence without retaining the
// raw error text.
func TransportFailureStatus(err error) string {
	if !retryableTransportError(err) {
		return ""
	}
	return "transport_error:" + transportKind(err)
}

func transportKind(err error) string {
	if err == nil {
		return ""
	}
	var network net.Error
	if errors.As(err, &network) && network.Timeout() {
		return "timeout"
	}
	return "connection_reset"
}

func retryableTransportKind(kind string) bool {
	switch kind {
	case "timeout", "connect_timeout", "connection_reset", "connection_aborted", "connection_broken_pipe":
		return true
	default:
		return false
	}
}

func transportCause(kind string) string {
	if strings.Contains(kind, "timeout") {
		return "connection_timeout"
	}
	return "connection_reset"
}

func statusCause(status int) string {
	switch status {
	case 429:
		return "rate_limited"
	case 500:
		return "internal_server_error"
	case 502:
		return "bad_gateway"
	case 503:
		return "service_unavailable"
	case 504:
		return "gateway_timeout"
	case 529:
		return "overloaded"
	default:
		return "transient_http_failure"
	}
}
