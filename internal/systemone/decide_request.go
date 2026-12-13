package systemone

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/jeffpierce/gormlin/internal/routing"
)

// question is one /v1/systemone question. Criteria is the score question's
// ordered legend, level 0 first, and that array order is the level order
// Tev1 answers in (option order changes its answers; a map would reorder
// them). The "noul" work question has none.
type question struct {
	Type         string   `json:"type"`
	Instructions string   `json:"instructions"`
	Criteria     []string `json:"criteria,omitempty"`
}

type decideRequest struct {
	Model     string              `json:"model"`
	State     string              `json:"state"`
	Questions map[string]question `json:"questions"`
	// KeepAlive is the operator's Ollama keep_alive for the decision model, sent
	// as configured ("30m", "-1m", "0").
	KeepAlive string `json:"keep_alive"`
}

// decideReply is one request's answers (shapes read from Ollama 0.40.4): a
// noul answer carries "noul", p(yes); a score answer carries probabilities
// keyed "0".."3", the weighted score and the model's confidence.
type decideReply struct {
	Answers map[string]struct {
		Type          string             `json:"type"`
		Noul          *float64           `json:"noul"`
		Score         float64            `json:"score"`
		Probabilities map[string]float64 `json:"probabilities"`
		Confidence    float64            `json:"confidence"`
	} `json:"answers"`
	Error string `json:"error"`
}

// maxReplyBytes bounds the decision reply (a few hundred bytes in practice;
// Ollama documents 64 KiB as its request limit).
const maxReplyBytes = 64 << 10

// asked is one question's request and what came back.
type asked struct {
	id         string
	reply      decideReply
	httpStatus int
	latencyMS  int64
	err        error
}

// ask sends one question on the state, alone in its own request.
func (c *Client) ask(ctx context.Context, spec routing.DecisionSpec, state, id string, q question) asked {
	call := asked{id: id}
	body, err := json.Marshal(decideRequest{Model: spec.Model, State: state, Questions: map[string]question{id: q}, KeepAlive: c.keepAliveValue()})
	if err != nil {
		call.err = fmt.Errorf("the request could not be built: %w", err)
		return call
	}
	started := time.Now()
	call.reply, call.httpStatus, call.err = c.post(ctx, body)
	call.latencyMS = time.Since(started).Milliseconds()
	return call
}

// requestFailure is the typed refusal for one failed request, or nil. ctx is
// the send's own context and callCtx the decision's bounded one, so a
// timeout is told apart from the send being cancelled.
func requestFailure(ctx, callCtx context.Context, call asked, verdict routing.Verdict) *routing.DecideError {
	var notJSON *badJSON
	switch {
	case destinationFailure(call.err) != nil:
		return destinationFailure(call.err)
	case errors.As(call.err, &notJSON):
		return &routing.DecideError{Cause: routing.DeciderBadReply, Message: fmt.Sprintf(
			"Ollama's decision reply for question %q could not be read (%s), so this message was not sent.", call.id, bounded(notJSON.Error()))}
	case call.err != nil && errors.Is(callCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil:
		return &routing.DecideError{Cause: routing.DeciderTimeout, Message: fmt.Sprintf(
			"The decision model did not answer question %q within %d ms (model loaded: %t), so this message was not sent. Send it again, or choose a model.",
			call.id, verdict.TimeoutMS, verdict.ModelLoaded)}
	case call.err != nil:
		return &routing.DecideError{Cause: routing.DeciderRequestFailed, Message: fmt.Sprintf(
			"The decision request to Ollama for question %q failed (%s), so this message was not sent.", call.id, netCause(call.err))}
	case call.httpStatus != http.StatusOK:
		return &routing.DecideError{Cause: routing.DeciderHTTPStatus, Message: fmt.Sprintf(
			"Ollama answered the decision request for question %q with HTTP %d (%s), so this message was not sent.",
			call.id, call.httpStatus, bounded(call.reply.Error))}
	}
	return nil
}

// post sends one decision request; the reply is decoded for 200 and for an
// error status (Ollama puts its cause in "error").
func (c *Client) post(ctx context.Context, body []byte) (decideReply, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.requestURL("/v1/systemone"), bytes.NewReader(body))
	if err != nil {
		return decideReply{}, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return decideReply{}, 0, err
	}
	defer resp.Body.Close()
	var reply decideReply
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxReplyBytes))
	if err != nil {
		return reply, resp.StatusCode, err
	}
	if err := json.Unmarshal(raw, &reply); err != nil && resp.StatusCode == http.StatusOK {
		return reply, resp.StatusCode, &badJSON{err}
	}
	return reply, resp.StatusCode, nil
}

type badJSON struct{ err error }

func (b *badJSON) Error() string { return "the reply was not JSON: " + b.err.Error() }

func bounded(text string) string {
	if text == "" {
		return "no cause given"
	}
	if len(text) > 200 {
		return text[:200]
	}
	return text
}
