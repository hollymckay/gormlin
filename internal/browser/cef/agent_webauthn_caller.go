package cef

// agent_webauthn_caller.go covers caller identity and delivery.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"time"
)

// webAuthnCaller checks the browser's record of the binding call's context at its arrival; it must be a default context of a named frame with a unique id.
func webAuthnCaller(contextID *int, c *webAuthnContext) string {
	switch {
	case contextID == nil:
		return "context_missing"
	case c == nil:
		return "context_unknown"
	case c.uniqueID == "":
		return "context_unique_missing"
	case c.frameID == "":
		return "frame_missing"
	case !c.isDefault:
		return "context_not_default"
	}
	return ""
}

// stillCaller reports whether contextID still names the live context recorded as was; a destroyed or replaced one does not.
func (h *webAuthnHook) stillCaller(contextID *int, was webAuthnContext) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	now, ok := h.contexts[*contextID]
	return ok && now == was
}

// root reads the root frame's document from Page.getFrameTree; the caller's frame must be it.
func (h *webAuthnHook) root(parent context.Context, caller webAuthnContext) (webAuthnRoot, string) {
	ctx, cancel := context.WithTimeout(parent, webAuthnCallTimeout)
	defer cancel()
	raw, err := h.dt.call(ctx, "Page.getFrameTree", map[string]any{})
	if err != nil {
		return webAuthnRoot{}, "frame_tree_failed"
	}
	var tree struct {
		FrameTree struct {
			Frame struct {
				ID             string `json:"id"`
				ParentID       string `json:"parentId"`
				LoaderID       string `json:"loaderId"`
				SecurityOrigin string `json:"securityOrigin"`
			} `json:"frame"`
		} `json:"frameTree"`
	}
	if json.Unmarshal(raw, &tree) != nil {
		return webAuthnRoot{}, "frame_tree_failed"
	}
	f := tree.FrameTree.Frame
	switch {
	case f.ID == "" || f.ParentID != "":
		return webAuthnRoot{}, "root_missing"
	case caller.frameID != f.ID:
		return webAuthnRoot{}, "subframe"
	case f.LoaderID == "":
		return webAuthnRoot{}, "loader_missing"
	}
	return webAuthnRoot{frameID: f.ID, loaderID: f.LoaderID, securityOrigin: f.SecurityOrigin}, ""
}

// sameDocument rereads the root and requires the frame, origin and loader read at entry.
func (h *webAuthnHook) sameDocument(ctx context.Context, caller webAuthnContext, was webAuthnRoot) string {
	now, cause := h.root(ctx, caller)
	switch {
	case cause != "":
		return cause
	case now.securityOrigin != was.securityOrigin:
		return "origin_changed"
	case now.loaderID != was.loaderID:
		return "loader_changed"
	}
	return ""
}

// refuse rejects the request only in the context whose unique id was recorded at its arrival, because a numeric context id can be reused by another document; without one the refusal is only observed, and a refusal carries nothing but the request id.
func (h *webAuthnHook) refuse(entry *webAuthnContext, id int64, deadline time.Time) {
	if entry == nil || entry.uniqueID == "" {
		return
	}
	h.deliver(deadline, map[string]any{"uniqueContextId": entry.uniqueID}, map[string]any{"id": id, "ok": false, "name": "NotAllowedError"})
}

// deliver evaluates one settle record in the target context only.
func (h *webAuthnHook) deliver(deadline time.Time, target map[string]any, record map[string]any) bool {
	encoded, err := json.Marshal(record)
	if err != nil {
		return false
	}
	params := map[string]any{"expression": webAuthnSettlePrefix + string(encoded) + ")", "returnByValue": true, "silent": true}
	for k, v := range target {
		params[k] = v
	}
	if limit := time.Now().Add(webAuthnCallTimeout); deadline.IsZero() || limit.Before(deadline) {
		deadline = limit
	}
	ctx, cancel := context.WithDeadline(context.WithoutCancel(h.ctx), deadline)
	defer cancel()
	raw, err := h.dt.call(ctx, "Runtime.evaluate", params)
	return err == nil && webAuthnDelivered(raw)
}

// webAuthnCredential is the page's PublicKeyCredential in WebAuthn's JSON
// form, byte fields in base64url, carrying the hook's own clientDataJSON.
func webAuthnCredential(ceremony string, a WebAuthnAnswer, clientData []byte) (map[string]any, bool) {
	fields := [][]byte{a.CredentialID, a.AttestationObject, a.AuthenticatorData, a.PublicKey, a.Signature, a.UserHandle}
	for _, f := range fields {
		if len(f) > webAuthnFieldMax {
			return nil, false
		}
	}
	if len(a.CredentialID) == 0 || len(a.CredentialID) > 1023 || len(a.Transports) > 8 {
		return nil, false
	}
	b64 := base64.RawURLEncoding.EncodeToString
	response := map[string]any{"clientDataJSON": b64(clientData), "authenticatorData": b64(a.AuthenticatorData)}
	switch ceremony {
	case "webauthn.create":
		if len(a.AttestationObject) == 0 {
			return nil, false
		}
		transports := a.Transports
		if transports == nil {
			transports = []string{}
		}
		response["attestationObject"] = b64(a.AttestationObject)
		response["transports"] = transports
		if len(a.PublicKey) > 0 {
			response["publicKey"] = b64(a.PublicKey)
		}
		response["publicKeyAlgorithm"] = a.PublicKeyAlgorithm
	default:
		if len(a.AuthenticatorData) == 0 || len(a.Signature) == 0 {
			return nil, false
		}
		response["signature"] = b64(a.Signature)
		if len(a.UserHandle) > 0 {
			response["userHandle"] = b64(a.UserHandle)
		}
	}
	credential := map[string]any{"id": b64(a.CredentialID), "rawId": b64(a.CredentialID), "type": "public-key",
		"response": response, "clientExtensionResults": map[string]any{}}
	if a.AuthenticatorAttachment == "platform" || a.AuthenticatorAttachment == "cross-platform" {
		credential["authenticatorAttachment"] = a.AuthenticatorAttachment
	}
	return credential, true
}
