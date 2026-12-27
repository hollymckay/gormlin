package main

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/tools/webfetch"
)

// fetchDocumentMeta reads what the DOM text reader cannot see: the main
// document's MIME type, decoded size and navigation status. These are page-
// visible diagnostics, never policy evidence. In particular a load event
// from before the settle cannot fill in a missing status for this document.
// Keep metadata best-effort except for a lost or blocked native document.
const fetchDocumentMeta = `(function(){try{var n=performance.getEntriesByType("navigation")[0];return JSON.stringify({content_type:String(document.contentType||"").slice(0,128),body_bytes:n?(n.decodedBodySize||0):0,http_status:n&&typeof n.responseStatus==="number"?n.responseStatus:0,navigator_language:String((navigator.languages&&navigator.languages[0])||navigator.language||"").slice(0,64)});}catch(_){return JSON.stringify({});}})()`

func (s *cefFetchSession) readDocumentMeta(ctx context.Context, page *webfetch.Page) error {
	raw, _, err := s.session.Eval(ctx, &page.Context, fetchDocumentMeta)
	if err != nil {
		var read *cef.ReadError
		if errors.As(err, &read) {
			switch read.Code {
			case "fetch_replacing", "stale_context", "unavailable", "closed", cef.RendererGoneCode:
				return err
			}
		}
		s.log.Warn("web_fetch document metadata unavailable", "module", "web_fetch", "effect", "pdf_and_empty_page_detection_degraded", "cause", err)
		return nil
	}
	var meta struct {
		ContentType string `json:"content_type"`
		BodyBytes   int64  `json:"body_bytes"`
		HTTPStatus  int    `json:"http_status"`
		Language    string `json:"navigator_language"`
	}
	if err := json.Unmarshal([]byte(raw), &meta); err != nil {
		s.log.Warn("web_fetch document metadata undecodable", "module", "web_fetch", "effect", "pdf_and_empty_page_detection_degraded", "cause", err)
		return nil
	}
	page.ContentType, page.BodyBytes, page.NavigatorLanguage = meta.ContentType, meta.BodyBytes, meta.Language
	if meta.HTTPStatus >= 100 && meta.HTTPStatus <= 599 {
		page.HTTPStatus = meta.HTTPStatus
	}
	return nil
}
