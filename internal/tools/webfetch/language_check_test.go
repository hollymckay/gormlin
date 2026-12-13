package webfetch

import "testing"

func TestCheckLanguage(t *testing.T) {
	for _, c := range []struct {
		requested, navigator, want string
		refused                    bool
	}{
		{"", "en-US", "", false},
		{"ja-JP,ja;q=0.9", "ja-JP", "applied", false},
		{"ja", "ja-JP", "applied", false},
		{"ja-JP;q=1, en", "JA", "applied", false},
		{"ja-JP,ja;q=0.9", "", "unverified", false},
		{"ja-JP,ja;q=0.9", "en-US", "", true},
	} {
		got, f := checkLanguage(c.requested, c.navigator)
		if got != c.want || (f != nil) != c.refused {
			t.Fatalf("checkLanguage(%q, %q) = %q, %v; want %q refused=%v", c.requested, c.navigator, got, f, c.want, c.refused)
		}
		if f != nil && f.code != codeLanguage {
			t.Fatalf("refusal code %q, want %q", f.code, codeLanguage)
		}
	}
}
