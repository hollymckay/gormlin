package artifact

import (
	"encoding/json"
	"mime"
	"net/http"
	"path/filepath"
	"strings"
)

func sniffText(data []byte, name string, ext detected, known bool, familyHint, kindHint, languageHint string) detected {
	// A supplied extension determines how text is stored, even when the
	// contents resemble another format. Inherited names are cleared by
	// inheritedName when an unnamed update should retarget.
	if suffix := filepath.Ext(name); suffix != "" {
		if known && (textFamily(ext.family) || ext.family == "spreadsheet" && (ext.extension == ".csv" || ext.extension == ".tsv")) {
			ext.extension = strings.ToLower(suffix)
			return ext
		}
		if familyHint == "code" || languageHint != "" {
			return detected{"code", "text/plain", strings.ToLower(suffix), languageHint}
		}
		return detected{"text", "text/plain", strings.ToLower(suffix), ""}
	}
	sample := data[:min(len(data), 8192)]
	s := strings.TrimSpace(strings.TrimPrefix(string(sample), "\ufeff"))
	lower := strings.ToLower(s)
	// An explicit .txt name is the caller's answer: no content guess below may
	// rename it, so it is checked before every one of them.
	plainTxt := strings.EqualFold(filepath.Ext(name), ".txt")
	switch {
	case plainTxt:
		return detected{"text", "text/plain", ".txt", ""}
	case htmlDocument(lower):
		return extensions[".html"]
	case firstElement(lower) == "svg":
		return extensions[".svg"]
	case known && ext.family == "markdown":
		return ext
	case known && ext.family == "mermaid":
		return ext
	case known && ext.family == "html":
		return ext
	case known && ext.family == "svg":
		return ext
	case known && ext.family == "code" && ext.language == "xml":
		return ext
	case json.Valid(data):
		return extensions[".json"]
	case known && ext.family == "spreadsheet" && (ext.extension == ".csv" || ext.extension == ".tsv"):
		return ext
	case strings.HasPrefix(s, "<?xml"):
		return extensions[".xml"]
	case strings.HasPrefix(s, "<"):
		return extensions[".html"]
	case known && ext.family == "code":
		return ext
	case familyHint == "code" || languageHint != "":
		d := detected{"code", "text/plain", ".txt", languageHint}
		if known && ext.family == "code" {
			d = ext
		}
		return d
	case strings.HasPrefix(s, "# ") || strings.Contains(s, "\n## ") || strings.HasPrefix(s, "- ") || strings.HasPrefix(s, "* "):
		return extensions[".md"]
	case strings.Contains(s, ",") && strings.Contains(s, "\n"):
		return extensions[".csv"]
	default:
		media, _, err := mime.ParseMediaType(http.DetectContentType(data[:min(len(data), 512)]))
		if err != nil || !strings.HasPrefix(media, "text/") {
			media = "text/plain"
		}
		return detected{"text", media, ".txt", ""}
	}
}

// inheritedName retains the stored name for ordinary unnamed updates, but
// lets unmistakable structured content retarget the artifact. Markdown keeps
// its existing special treatment of JSON scalars and inline HTML.
func inheritedName(stored string, data []byte) string {
	s := strings.TrimSpace(strings.TrimPrefix(string(data[:min(len(data), 8192)]), "\ufeff"))
	lower := strings.ToLower(s)
	markdown := strings.EqualFold(filepath.Ext(stored), ".md")
	if htmlDocument(lower) || firstElement(lower) == "svg" || strings.HasPrefix(s, "<?xml") ||
		json.Valid(data) && (!markdown || strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[")) {
		return ""
	}
	return stored
}

func htmlDocument(s string) bool {
	return strings.HasPrefix(s, "<!doctype html") || strings.HasPrefix(s, "<html") || strings.Contains(s, "<html ") ||
		strings.Contains(s, "<head") || strings.Contains(s, "<body")
}

func firstElement(s string) string {
	for len(s) > 0 {
		s = strings.TrimSpace(s)
		if s == "" || s[0] != '<' {
			return ""
		}
		if strings.HasPrefix(s, "<!--") {
			if end := strings.Index(s, "-->"); end >= 0 {
				s = s[end+3:]
				continue
			}
			return ""
		}
		if strings.HasPrefix(s, "<?") || strings.HasPrefix(s, "<!") {
			if end := strings.IndexByte(s, '>'); end >= 0 {
				s = s[end+1:]
				continue
			}
			return ""
		}
		i := 1
		for i < len(s) && (s[i] == '/' || s[i] == '_' || s[i] == ':' || s[i] >= 'a' && s[i] <= 'z' || s[i] >= 'A' && s[i] <= 'Z' || s[i] >= '0' && s[i] <= '9' || s[i] == '-') {
			i++
		}
		return strings.ToLower(s[1:i])
	}
	return ""
}
