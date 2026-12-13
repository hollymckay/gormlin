package webfetch

import "testing"

func TestCheckLanguage(t *testing.T) {
	for _, c := range []struct{ requested, navigator, want string }{
		{"", "en-US", ""},
		{"ja-JP,ja;q=0.9", "ja-JP", "navigator_matches"},
		{"ja", "ja-JP", "navigator_matches"},
		{"ja-JP;q=1, en", "JA", "navigator_matches"},
		{"ja-JP,ja;q=0.9", "", "navigator_unreported"},
		{"ja-JP,ja;q=0.9", "en-US", "navigator_differs"},
	} {
		if got := checkLanguage(c.requested, c.navigator); got != c.want {
			t.Fatalf("checkLanguage(%q, %q) = %q, want %q", c.requested, c.navigator, got, c.want)
		}
	}
}
