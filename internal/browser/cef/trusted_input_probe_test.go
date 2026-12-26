//go:build ceftrustedinput && (windows || linux)

package cef

// Trust gate as an automated check: host-injected click and key events
// (the same ClickContext / KeySequenceContext / TextKeyContext the browser
// tool family drives) must reach a real document as isTrusted === true.
//
// Needs a real CEF runtime and a display; it opens a visible CEF Views window.
// Run it with tools/cef/README.md's command. The runtime directory comes from
// GORMLIN_CEF_RELEASE_DIR (see trusted_input_main_*_test.go).

import ()

const trustedInputProbeRootEnv = "GORMLIN_CEF_TRUSTED_INPUT_PROBE_ROOT"
