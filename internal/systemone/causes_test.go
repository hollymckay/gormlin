package systemone

import (
	"context"

	"errors"
	"fmt"

	"net/url"
	"strings"

	"testing"

	"github.com/jeffpierce/gormlin/internal/routing"
)

// This models net/http/client.go's flattened malformed-Location error exactly:
// %v consumes the typed URL parse error before CheckRedirect can inspect it.
// No network, profile, or model is required by these regression operands.
func TestNetCauseNeverExposesMalformedLocationOperand(t *testing.T) {
	for _, location := range []string{"/private?token=secret%zz", "/private%zz?token=secret"} {
		inner := fmt.Errorf("failed to parse Location header %q: %v", location, errors.New("invalid URL escape"))
		wrapped := &url.Error{Op: "Post", URL: "http://user:password@localhost/private?token=secret", Err: inner}
		cases := []error{inner, wrapped, fmt.Errorf("outer secret: %w", &url.Error{Op: "Get", URL: location, Err: wrapped})}
		for _, err := range cases {
			got := netCause(err)
			if got != "Ollama returned an invalid redirect address; check its local HTTP configuration" {
				t.Fatalf("unexpected safe category: %q", got)
			}
			assertNoURLOperands(t, got)
			failure := requestFailure(context.Background(), context.Background(), asked{id: "work", err: err}, routing.Verdict{})
			if failure == nil || failure.Cause != routing.DeciderRequestFailed {
				t.Fatal("missing typed decision failure")
			}
			assertNoURLOperands(t, failure.Message)
		}
	}
}

func assertNoURLOperands(t *testing.T, text string) {
	t.Helper()
	for _, token := range []string{"private", "token=", "secret", "%zz", "password", "http://"} {
		if strings.Contains(text, token) {
			t.Fatalf("URL/header operand leaked into output: %q", text)
		}
	}
}
