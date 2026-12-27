package main

import (
	"context"
	"encoding/json"

	"github.com/jeffpierce/gormlin/internal/tools/webfetch"
)

// fetchDocumentMeta reads what the DOM text reader cannot see: the main
// document's MIME type and decoded size. A PDF shows in the viewer with no DOM
// text, so without this it reads as an empty page. Best effort: a failure is
// logged and the page is returned without the fields, unless the document
// itself is being replaced. Then the render poll needs a fresh page too.
const fetchDocumentMeta = `(function(){try{var n=performance.getEntriesByType("navigation")[0];return JSON.stringify({content_type:String(document.contentType||"").slice(0,128),body_bytes:n?(n.decodedBodySize||0):0,navigator_language:String((navigator.languages&&navigator.languages[0])||navigator.language||"").slice(0,64)});}catch(_){return JSON.stringify({});}})()`

func (s *cefFetchSession) readDocumentMeta(ctx context.Context, page *webfetch.Page) error {
	raw, _, err := s.session.Eval(ctx, nil, fetchDocumentMeta)
	if err != nil {
		if coded, ok := err.(interface{ ReadErrorCode() string }); ok && coded.ReadErrorCode() == "fetch_replacing" {
			return err
		}
		s.log.Warn("web_fetch document metadata unavailable", "module", "web_fetch", "effect", "pdf_and_empty_page_detection_degraded", "cause", err)
		return nil
	}
	var meta struct {
		ContentType string `json:"content_type"`
		BodyBytes   int64  `json:"body_bytes"`
		Language    string `json:"navigator_language"`
	}
	if err := json.Unmarshal([]byte(raw), &meta); err != nil {
		s.log.Warn("web_fetch document metadata undecodable", "module", "web_fetch", "effect", "pdf_and_empty_page_detection_degraded", "cause", err)
		return nil
	}
	page.ContentType, page.BodyBytes, page.NavigatorLanguage = meta.ContentType, meta.BodyBytes, meta.Language
	return nil
}
