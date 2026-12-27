// Gormlin-native; nothing ported.
//
// browser_takeover.go is the operator takeover listener: a loopback HTTP
// listener, reached by an SSH forward, that admits one viewer holding both a
// single-use ticket minted for the current park of a session's tab and the
// operator credential from a 0600 file. One mutex orders park begin and end,
// ticket mint and consumption, the credential budget, the viewer slot and the
// native input unit, so no admission or grant outlives the state it checked.
package main

// browser_takeover_http.go covers takeover HTTP admission.

import (
	"io"
	"net/http"
	"strings"
)

// ServeHTTP gates every path on Host and serves only POST /admit, whose query
// carries the target and ticket and whose bounded body is the credential.
func (l *takeoverListener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Host != l.expectedHost {
		http.Error(w, takeoverRefuse(takeoverHostMismatch).Error(), http.StatusForbidden)
		return
	}
	if r.URL.Path != "/admit" && l.routes != nil {
		l.routes.ServeHTTP(w, r)
		return
	}
	if r.URL.Path != "/admit" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "takeover refused: admission needs POST", http.StatusMethodNotAllowed)
		return
	}
	credential, err := io.ReadAll(http.MaxBytesReader(w, r.Body, takeoverMaxCredentialBytes))
	if err != nil {
		http.Error(w, takeoverRefuse(takeoverCredentialTooLarge).Error(), http.StatusRequestEntityTooLarge)
		return
	}
	query := r.URL.Query()
	viewer, err := l.admit(takeoverAdmission{
		host:       r.Host,
		origins:    r.Header.Values("Origin"),
		target:     takeoverTarget{session: query.Get("session"), tab: query.Get("tab")},
		ticket:     query.Get("ticket"),
		credential: credential,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	// The claim currently lasts for the request; the frames connection will hold it.
	defer l.endViewer(viewer)
	w.WriteHeader(http.StatusNoContent)
}

// checkHeaders refuses a foreign Host and an absent, null, ambiguous or foreign
// Origin against the values fixed at listener setup.
func (l *takeoverListener) checkHeaders(host string, origins []string) error {
	if host != l.expectedHost {
		return takeoverRefuse(takeoverHostMismatch)
	}
	origin := ""
	if len(origins) == 1 {
		origin = origins[0]
	}
	switch {
	case len(origins) > 1 || strings.ContainsAny(origin, ", "):
		return takeoverRefuse(takeoverOriginAmbiguous)
	case origin == "":
		return takeoverRefuse(takeoverOriginMissing)
	case origin == "null":
		return takeoverRefuse(takeoverOriginNull)
	case origin != l.expectedOrigin:
		return takeoverRefuse(takeoverOriginForeign)
	}
	return nil
}
