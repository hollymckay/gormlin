//go:build linux

package main

// browser_mcp_passkey_navigation_test.go covers ceremony page navigation.

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

// passkeyTicketBridge is headlessPasskeyBridge with headlessPasskeysOn true:
// the native ceremony is the proof that switch waits for, so the child attaches
// the production ticket's authenticator while production keeps it off.
func passkeyTicketBridge(creation headlessCreation) (headlessPasskeyAttach, bool) {
	ticket, ok := creation.(*cef.AgentCreationTicket)
	if !ok {
		return nil, false
	}
	return func(ctx context.Context, userVerified bool, passkeys []cef.Passkey) (headlessPasskeys, error) {
		a, err := ticket.OpenPasskeys(ctx, userVerified, passkeys)
		if err != nil {
			return nil, err
		}
		return a, nil
	}, true
}

// nativeNavigate loads url in the session's production page and reads, through the face, until that document has loaded, bounded at 10 s.
func nativeNavigate(page **cef.AgentCreationTicket, opened chan *cef.AgentCreationTicket, url string, call func(string) profileReply) profileReply {
	if *page == nil {
		select {
		case *page = <-opened:
		case <-time.After(5 * time.Second):
			return profileReply{text: "the session's page was not opened", isError: true}
		}
	}
	o, _ := (*page).Observe()
	if o.Session == nil {
		return profileReply{text: "the session's page is not published", isError: true}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := o.Session.Navigate(ctx, url); err != nil {
		return profileReply{text: "native navigate: " + err.Error(), isError: true}
	}
	// A read sent while a cross-site load replaces the renderer waits out its 5 s read deadline, so the loop spans two read deadlines and reports the first failure.
	firstFailure := ""
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		r := call(`{"action":"evaluate","script":"location.href + ' ' + document.readyState + ' ' + !!document.getElementById('status')"}`)
		if r.isError && firstFailure == "" {
			firstFailure = r.text
		}
		if !r.isError && strings.Contains(r.text, url) && strings.Contains(r.text, "complete true") {
			return r
		}
	}
	return profileReply{text: "the page did not load " + url + " within 10 s; first failed read: " + firstFailure, isError: true}
}

// passkeyReplyOf is one tools/call reply line as the client reads it.
func passkeyReplyOf(line string) profileReply {
	var reply struct {
		Result *struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if json.Unmarshal([]byte(line), &reply) != nil || reply.Result == nil {
		return profileReply{text: line, isError: true}
	}
	var texts []string
	for _, c := range reply.Result.Content {
		texts = append(texts, c.Text)
	}
	return profileReply{text: strings.Join(texts, "\n"), isError: reply.Result.IsError}
}
