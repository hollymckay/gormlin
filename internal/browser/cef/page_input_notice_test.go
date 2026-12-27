//go:build windows || darwin || linux

package cef

import (
	"testing"
	"time"
)

// TestNotePageInputFilter pins what counts as the person taking over a page
// (gormlin_bugs:368): a press or a key on a page, not a release, a wheel (the
// person may scroll and read along) or the same press on something that is not
// a page.
func TestNotePageInputFilter(t *testing.T) {
	notices := make(chan PageInput, 8)
	SetPageInputObserver(func(in PageInput) { notices <- in })
	defer SetPageInputObserver(nil)

	page := inputTarget{role: pageInputRole, handle: 42}
	notePageInput(inputMouseDown, page)
	notePageInput(inputKeyDown, page)
	notePageInput(inputWheel, page)                                 // scrolling is not taking over
	notePageInput(inputMouseUp, page)                               // a release is not a press
	notePageInput(inputKeyUp, page)                                 // nor is a release of a key
	notePageInput(inputMouseDown, inputTarget{role: 1, handle: 42}) // the shell, not a page
	notePageInput(inputMouseDown, inputTarget{role: 0, handle: 0})  // no window at all
	notePageInput(inputMouseDown, inputTarget{role: 4, handle: 0})  // a Gormlin window with no page

	want := []PageInput{{Handle: 42, Kind: PageInputClick}, {Handle: 42, Kind: PageInputKey}}
	for _, w := range want {
		select {
		case got := <-notices:
			if got != w {
				t.Fatalf("notice = %+v, want %+v", got, w)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("no notice %+v arrived (observer never called)", w)
		}
	}
	select {
	case got := <-notices:
		t.Fatalf("unexpected notice %+v: only a press or key on a page counts", got)
	case <-time.After(100 * time.Millisecond):
	}
}
