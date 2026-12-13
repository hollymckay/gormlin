package webfetch

import (
	"fmt"
	"strings"
)

// codeLanguage refuses a page that loaded without the requested language.
const codeLanguage = "ERR-WEB-FETCH-LANGUAGE"

// checkLanguage compares the first language the caller asked for with the
// language the loaded page actually got (navigator.languages[0], read from
// the page itself). It returns "" when no language was requested, "applied"
// when the primary subtags match (ja-JP asked, ja-JP or ja given), and
// "unverified" when the page reported no language. A page that reports a
// different language is refused, never returned as if it were the requested
// one.
func checkLanguage(requested, navigator string) (string, *failure) {
	if requested == "" {
		return "", nil
	}
	want := firstLanguage(requested)
	got := strings.TrimSpace(navigator)
	if got == "" {
		return "unverified", nil
	}
	if strings.EqualFold(primarySubtag(want), primarySubtag(got)) {
		return "applied", nil
	}
	return "", &failure{code: codeLanguage, message: fmt.Sprintf(
		"the page loaded with browser language %q instead of the requested %q, so Gormlin withheld it; fetch again",
		languageForLog(got), languageForLog(want))}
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
