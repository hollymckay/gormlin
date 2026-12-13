package webfetch

import (
	"strings"
)

// checkLanguage reports what a language fetch can observe about its own
// language on the loaded page. The requested language is the Accept-Language
// header the site negotiates on; the real-CEF witness
// TestFetchBrowserAcceptLanguage saw it on the wire in 40 of 40 runs.
// navigator.languages follows it only most of the time (36 of 40 runs: the
// page's renderer can take its language before the preference reaches it), so
// it is reported, never used to refuse a page the site served for the right
// header. It returns "" when no language was requested, "navigator_matches"
// or "navigator_differs" when the page reported its navigator language, and
// "navigator_unreported" when it did not.
func checkLanguage(requested, navigator string) string {
	if requested == "" {
		return ""
	}
	got := strings.TrimSpace(navigator)
	if got == "" {
		return "navigator_unreported"
	}
	if strings.EqualFold(primarySubtag(firstLanguage(requested)), primarySubtag(got)) {
		return "navigator_matches"
	}
	return "navigator_differs"
}

// firstLanguage is the first tag of an Accept-Language value, without its q.
func firstLanguage(value string) string {
	first, _, _ := strings.Cut(value, ",")
	tag, _, _ := strings.Cut(first, ";")
	return strings.TrimSpace(tag)
}

func primarySubtag(tag string) string {
	primary, _, _ := strings.Cut(tag, "-")
	return strings.TrimSpace(primary)
}
