package webfetch

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/browser/dom"
)

type fakeSession struct {
	events chan Event
	page   Page
	closed bool
}

func (f *fakeSession) Extract(_ context.Context, selector string) (dom.Extraction, error) {
	return dom.Extraction{URL: f.page.URL, Title: f.page.Title, Text: f.page.Text, Selector: selector}, nil
}

func (f *fakeSession) Events() <-chan Event               { return f.events }
func (f *fakeSession) Read(context.Context) (Page, error) { return f.page, nil }
func (f *fakeSession) Close(context.Context) error        { f.closed = true; return nil }

type fakeOpener struct{ session *fakeSession }

func (o fakeOpener) Open(context.Context, string, string) (Session, error) { return o.session, nil }
