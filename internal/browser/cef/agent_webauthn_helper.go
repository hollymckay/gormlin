package cef

// agent_webauthn_helper.go -- the WebAuthnHelper that hands one checked
// ceremony to the host's caBLE helper
// as one request packet and reads its one reply packet; the transport lives in
// agent_webauthn_helper_linux.go. Every failure is ErrWebAuthn, so no peer text
// or payload byte reaches a diagnostic.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/user"
	"strconv"
	"time"
	"unicode/utf8"
)

const (
	// The client caps each exchange at 300 seconds; a helper may end it sooner.
	webAuthnHelperExchangeMax = 300 * time.Second
	// webAuthnHelperStep bounds the connect and the send inside the exchange.
	webAuthnHelperStep = 5 * time.Second
	// webAuthnHelperRequestMax and webAuthnHelperReplyMax bound the request and reply packets.
	webAuthnHelperRequestMax = 96 << 10
	webAuthnHelperReplyMax   = 160 << 10
	// webAuthnHelperTimeoutMin and webAuthnHelperTimeoutMax are the helper's accepted timeout_ms range; a shorter budget is refused, never extended.
	webAuthnHelperTimeoutMin = 1000
	webAuthnHelperTimeoutMax = 600000
)

// webAuthnHelperClient is one helper address, the listener uid it must prove and the cap on one exchange.
type webAuthnHelperClient struct {
	socket   string
	uid      uint32
	exchange time.Duration
}

// webAuthnHelperDecoded runs after an answer is decoded and before it is returned; it is the fail point at which a test ends the ceremony's context.
var webAuthnHelperDecoded = func() {}

func newWebAuthnHelperClient(socket string, uid uint32, exchange time.Duration) *webAuthnHelperClient {
	return &webAuthnHelperClient{socket: socket, uid: uid, exchange: exchange}
}

// webAuthnHelperUnresolved is the helper when configuration or account lookup fails; every ceremony fails without connecting.
type webAuthnHelperUnresolved struct{}

func (webAuthnHelperUnresolved) Ceremony(context.Context, WebAuthnRequest) (WebAuthnAnswer, error) {
	return WebAuthnAnswer{}, webAuthnFault("helper_unresolved")
}

func webAuthnHelperAddress(lookupEnv func(string) (string, bool)) (socket, account string, ok bool) {
	socket, hasSocket := lookupEnv("GORMLIN_PASSKEY_HELPER_SOCKET")
	account, hasAccount := lookupEnv("GORMLIN_PASSKEY_HELPER_USER")
	if !hasSocket && !hasAccount {
		return "@gormlin-passkey-helper/hook", "gormlin-passkey-helper", true
	}
	if !hasSocket || !hasAccount || len(socket) < 2 || socket[0] != '@' || account == "" {
		return "", "", false
	}
	return socket, account, true
}

// NewWebAuthnHelper verifies the listener UID before sending a request.
// Override the abstract socket and account together as described in docs/howto/passkey-helper.md.
func NewWebAuthnHelper() WebAuthnHelper {
	return newWebAuthnHelper(os.LookupEnv)
}

func newWebAuthnHelper(lookupEnv func(string) (string, bool)) WebAuthnHelper {
	socket, account, ok := webAuthnHelperAddress(lookupEnv)
	if !ok {
		return webAuthnHelperUnresolved{}
	}
	u, err := user.Lookup(account)
	if err != nil {
		return webAuthnHelperUnresolved{}
	}
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return webAuthnHelperUnresolved{}
	}
	return newWebAuthnHelperClient(socket, uint32(uid), webAuthnHelperExchangeMax)
}

// Ceremony sends one request whose budget is the earlier of ctx's deadline and 300 s, waits no longer than that or the client's exchange cap, and returns only an intact ok answer read and decoded before either ends.
func (c *webAuthnHelperClient) Ceremony(ctx context.Context, request WebAuthnRequest) (WebAuthnAnswer, error) {
	now := time.Now()
	budget := now.Add(webAuthnHelperExchangeMax)
	if d, ok := ctx.Deadline(); ok && d.Before(budget) {
		budget = d
	}
	deadline := now.Add(c.exchange)
	if budget.Before(deadline) {
		deadline = budget
	}
	timeoutMS := budget.Sub(now).Milliseconds()
	if timeoutMS < webAuthnHelperTimeoutMin {
		return WebAuthnAnswer{}, webAuthnFault("helper_budget_short")
	}
	packet, ok := webAuthnHelperRequestPacket(request, min(timeoutMS, webAuthnHelperTimeoutMax))
	if !ok {
		return WebAuthnAnswer{}, webAuthnFault("helper_send_failed")
	}
	exchange, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	reply, err := c.roundTrip(exchange, deadline, packet)
	if err != nil {
		switch {
		case exchange.Err() == context.Canceled:
			err = webAuthnFault("helper_closed")
		case !time.Now().Before(deadline):
			err = webAuthnFault("helper_timeout")
		}
		return WebAuthnAnswer{}, err
	}
	answer, ok := webAuthnHelperAnswer(request.Type, reply)
	webAuthnHelperDecoded()
	// An answer decoded after the ceremony ended or its deadline passed is refused, because the page has already been told to give up.
	if exchange.Err() == context.Canceled {
		return WebAuthnAnswer{}, webAuthnFault("helper_closed")
	}
	if !time.Now().Before(deadline) {
		return WebAuthnAnswer{}, webAuthnFault("helper_late")
	}
	if !ok {
		return WebAuthnAnswer{}, webAuthnReplyFault(reply)
	}
	return answer, nil
}

// webAuthnHelperRequestPacket is the helper's request, exactly its six keys, within its size bound.
func webAuthnHelperRequestPacket(r WebAuthnRequest, timeoutMS int64) ([]byte, bool) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	// HTML escaping would grow each '<' of the page's options sixfold for no reader of the packet.
	e.SetEscapeHTML(false)
	err := e.Encode(struct {
		Type           string          `json:"type"`
		RPID           string          `json:"rp_id"`
		Origin         string          `json:"origin"`
		ClientDataHash string          `json:"client_data_hash"`
		Options        json.RawMessage `json:"options"`
		TimeoutMS      int64           `json:"timeout_ms"`
	}{r.Type, r.RPID, r.Origin, base64.RawURLEncoding.EncodeToString(r.ClientDataHash[:]), r.Options, timeoutMS})
	packet := bytes.TrimSuffix(b.Bytes(), []byte("\n"))
	if err != nil || len(packet) > webAuthnHelperRequestMax {
		return nil, false
	}
	return packet, true
}

// webAuthnHelperAnswer reads the helper's reply: only {outcome:"ok",credential} with exactly the ceremony's expected keys is an answer.
func webAuthnHelperAnswer(ceremony string, reply []byte) (WebAuthnAnswer, bool) {
	doc, ok := webAuthnStrictObject(reply)
	if !ok || len(doc) != 2 || string(doc["outcome"]) != `"ok"` || doc["credential"] == nil {
		return WebAuthnAnswer{}, false
	}
	c, ok := webAuthnStrictObject(doc["credential"])
	if !ok {
		return WebAuthnAnswer{}, false
	}
	var a WebAuthnAnswer
	var err error
	fields := map[string]*[]byte{"credential_id": &a.CredentialID, "authenticator_data": &a.AuthenticatorData}
	required := 4
	switch ceremony {
	case "webauthn.create":
		fields["attestation_object"], fields["public_key"] = &a.AttestationObject, &a.PublicKey
		required = 7
		raw, ok := c["transports"]
		var transports []json.RawMessage
		if !ok || !bytes.HasPrefix(raw, []byte("[")) || json.Unmarshal(raw, &transports) != nil {
			return WebAuthnAnswer{}, false
		}
		a.Transports = []string{}
		for _, t := range transports {
			s, ok := webAuthnJSONString(t)
			if !ok {
				return WebAuthnAnswer{}, false
			}
			a.Transports = append(a.Transports, s)
		}
		alg, ok := c["public_key_algorithm"]
		if !ok {
			return WebAuthnAnswer{}, false
		}
		if a.PublicKeyAlgorithm, err = strconv.ParseInt(string(alg), 10, 64); err != nil {
			return WebAuthnAnswer{}, false
		}
	case "webauthn.get":
		fields["signature"] = &a.Signature
		if _, ok := c["user_handle"]; ok {
			fields["user_handle"] = &a.UserHandle
			required = 5
		}
	default:
		return WebAuthnAnswer{}, false
	}
	if len(c) != required {
		return WebAuthnAnswer{}, false
	}
	if a.AuthenticatorAttachment, ok = webAuthnJSONString(c["authenticator_attachment"]); !ok {
		return WebAuthnAnswer{}, false
	}
	for key, field := range fields {
		s, ok := webAuthnJSONString(c[key])
		if !ok {
			return WebAuthnAnswer{}, false
		}
		// Strict decoding still skips CR and LF, so only a value that re-encodes to itself is canonical unpadded base64url.
		if *field, err = base64.RawURLEncoding.Strict().DecodeString(s); err != nil || base64.RawURLEncoding.EncodeToString(*field) != s {
			return WebAuthnAnswer{}, false
		}
	}
	return a, true
}

// webAuthnJSONString is raw as a JSON string; null, a number or an absent member is none.
func webAuthnJSONString(raw json.RawMessage) (string, bool) {
	var s string
	if !bytes.HasPrefix(raw, []byte(`"`)) || json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

// webAuthnStrictObject is one JSON object with unique keys and nothing after it, its values unparsed; invalid UTF-8, a duplicate key or a trailing byte is none, because encoding/json would accept each silently.
func webAuthnStrictObject(data []byte) (map[string]json.RawMessage, bool) {
	if !utf8.Valid(data) || !json.Valid(data) {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	out := map[string]json.RawMessage{}
	for d.More() {
		t, err := d.Token()
		key, isKey := t.(string)
		if err != nil || !isKey {
			return nil, false
		}
		if _, dup := out[key]; dup {
			return nil, false
		}
		var v json.RawMessage
		if d.Decode(&v) != nil {
			return nil, false
		}
		out[key] = v
	}
	if t, err := d.Token(); err != nil || t != json.Delim('}') {
		return nil, false
	}
	return out, true
}
