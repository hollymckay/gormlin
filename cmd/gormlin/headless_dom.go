package main

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/browser/dom"
	"github.com/jeffpierce/gormlin/internal/seam"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

// headlessDOM reads and measures the headless page through the same shared
// injected-DOM readers as the visible browser, so both surfaces return
// identical snapshot, text and target shapes. It deliberately lacks the
// accessibility-tree, axe and contrast readers: those need the visible page's
// native accessibility registration, and the family reports them unavailable.
type headlessDOM struct{ surface *headlessSurface }

func (d headlessDOM) Document(ctx context.Context) (browsertools.FillDocument, error) {
	origin, pin, err := d.surface.nativeRead(ctx, nil, `location.origin`)
	return browsertools.FillDocument{Context: pin, Origin: origin}, err
}

func (d headlessDOM) Fill(ctx context.Context, document browsertools.FillDocument, selector, text string) string {
	s := d.surface
	s.fields.Lock()
	s.origins.Add(document.Origin)
	s.fields.Unlock()
	return dom.NativeFillField(ctx, s.bundled, document.Context, selector, text)
}

func (d headlessDOM) ReadPage(ctx context.Context, format string, expected *seam.BrowserReadContext) (dom.PageRead, error) {
	d.surface.fields.RLock()
	defer d.surface.fields.RUnlock()
	return dom.NativeReadPage(ctx, d.surface.nativeRead, format, expected, d.surface.origins)
}

func (d headlessDOM) Snapshot(ctx context.Context) ([]browsertools.SnapshotElement, error) {
	page, err := d.ReadPage(ctx, "elements", nil)
	if err != nil {
		return nil, err
	}
	return snapshotElements(page), nil
}

func (d headlessDOM) Text(ctx context.Context) (string, error) {
	page, err := d.ReadPage(ctx, "text", nil)
	return page.Text, err
}

func (d headlessDOM) ResolveTarget(ctx context.Context, selector string) (browsertools.Target, error) {
	return resolveTarget(ctx, d.surface.nativeRead, selector)
}

func (d headlessDOM) ReadTargetValue(ctx context.Context, target browsertools.Target, selector string) (browsertools.TargetReadback, error) {
	d.surface.fields.RLock()
	defer d.surface.fields.RUnlock()
	return readTargetValue(ctx, d.surface.nativeRead, target, selector, d.surface.origins)
}

func (d headlessDOM) ReadViewport(ctx context.Context, expected *seam.BrowserReadContext) (dom.ViewportRead, error) {
	return dom.NativeReadViewport(ctx, d.surface.nativeRead, expected)
}

// Evaluate and SelectOption are the page-script port (browsertools.ScriptDOM),
// over the same native script functions the visible browser's cefDOM calls.
func (d headlessDOM) Evaluate(ctx context.Context, expected *seam.BrowserReadContext, script string) (dom.Evaluation, error) {
	return dom.NativeEvaluate(ctx, d.surface.nativeRead, expected, script)
}

func (d headlessDOM) SelectOption(ctx context.Context, expected *seam.BrowserReadContext, selector, optionText, optionValue, matchMode string) (dom.OptionSelection, error) {
	return dom.NativeSelectOption(ctx, d.surface.nativeRead, expected, selector, optionText, optionValue, matchMode)
}
