package mcpclient

import (
	"strings"

	"testing"
)

// The stderr tail used to cut to size before redacting (stderr_tail.go Write
// then String), so a credential whose prefix fell off the front was exposed:
// observed on the old code, "key=FRAGMENTSECRET99" with "api_" cut away.
func TestStderrTailRedactsBeforeCutting(t *testing.T) {
	const secret = "FRAGMENTSECRET99"
	key := "api_key=" + secret
	cases := map[string][]string{
		// The old cut fell 4 bytes into the key, on one line.
		"cut inside the key": {"lead " + key + strings.Repeat(" ", maxStderrTail-(len(key)-4))},
		// One line far longer than the window: no line break to trim at.
		"no line break": {strings.Repeat("ab ", stderrWindow/3) + key + strings.Repeat(" pad", maxStderrTail/4)},
		// Many small writes, the key split between two of them.
		"split writes": {strings.Repeat("noise line\n", 600), "api_k", "ey=" + secret, strings.Repeat(" ", maxStderrTail-8)},
		// The key's value at the very front of a window that lost its prefix.
		"value at the window front": {strings.Repeat("x", 10), "api_key=" + secret + strings.Repeat(" y", stderrWindow)},
	}
	for name, writes := range cases {
		t.Run(name, func(t *testing.T) {
			var tail stderrTail
			for _, w := range writes {
				_, _ = tail.Write([]byte(w))
			}
			got := tail.String()
			if len(got) > maxStderrTail {
				t.Fatalf("tail is %d bytes, max %d", len(got), maxStderrTail)
			}
			for n := 6; n <= len(secret); n++ {
				for i := 0; i+n <= len(secret); i++ {
					if strings.Contains(got, secret[i:i+n]) {
						t.Fatalf("tail exposes the fragment %q of the key: %q", secret[i:i+n], got[:min(len(got), 120)])
					}
				}
			}
		})
	}
}
