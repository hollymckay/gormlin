package webfetch

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/browser/dom"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type fakeSession struct {
	events chan Event
	page   Page
	closed bool
}

func (f *fakeSession) Confirm(_ context.Context, expected seam.BrowserReadContext) error {
	if f.page.Context != expected {
		return &dom.NativeReadError{Code: "stale_context"}
	}
	return nil
}

func (f *fakeSession) Extract(ctx context.Context, selector string, expected seam.BrowserReadContext) (dom.Extraction, error) {
	if err := f.Confirm(ctx, expected); err != nil {
		return dom.Extraction{}, err
	}
	return dom.Extraction{Context: expected, URL: f.page.URL, Title: f.page.Title, Text: f.page.Text, Selector: selector}, nil
}

func (f *fakeSession) Events() <-chan Event               { return f.events }
func (f *fakeSession) Read(context.Context) (Page, error) { return f.page, nil }
func (f *fakeSession) Close(context.Context) error        { f.closed = true; return nil }

type fakeOpener struct{ session *fakeSession }

func (o fakeOpener) Open(context.Context, string, string) (Session, error) { return o.session, nil }
