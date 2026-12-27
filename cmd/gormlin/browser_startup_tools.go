package main

import (
	"context"
	"errors"
	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/tools"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
	"github.com/jeffpierce/gormlin/internal/tools/webfetch"
	toolswebsearch "github.com/jeffpierce/gormlin/internal/tools/websearch"
	"path/filepath"
)

func (b *browserWiring) registerStartupBrowserTools(reg *tools.Registry, dataRoot, standingID string) error {
	host := b.startupState.host
	b.readSnaps = newBrowserReadSnapshots(b.log)
	// Registration mirrors toolwiring.go's stamp: policy first inside the
	// family's Dispatch, origin supplied here because the dispatch context
	// (internal/message toolloop) carries no provenance of its own.
	family := &browsertools.Family{
		AdmitMutation:       b.admitBrowserMutation,
		ReadHostSnapshot:    b.readHostSnapshot,
		Navigation:          b.issueNavigation,
		NewTab:              b.newToolTab,
		ListTabs:            b.listToolTabs,
		Document:            b.adapter.boundDocument,
		GuardFileNavigation: b.guardFileNavigation,
		SwitchTab:           b.switchToolTab,
		CloseTab:            b.closeToolTab,
		AnswerDialog:        b.answerToolDialog,
		Host:                b.adapter,
		DOM:                 cefDOM{hostAdapter: b.adapter, wiring: b},
		Objects:             &objects.Store{Root: filepath.Join(dataRoot, "objects")},
		Policy:              tools.TierPolicy{},
		GuardTarget:         b.guardAgentTarget,
		BeginAction:         b.beginBrowserAgentAction,
		TakeOperatorMark:    b.takeOperatorMark,
		Snapshots:           b.readSnaps,
		SiteBlocks:          b.takeSiteBlocks,
	}
	origin := tools.Origin{Kind: "local-gui", ID: standingID}
	// Spawned children and DAG workers browse in an invisible browser of their
	// own (headless_pool.go); everything else drives the operator's browser.
	headless := newHeadlessBrowsers(host, b, family.Objects, b.log)
	b.headless = headless
	b.startSiteGate(host, b.newBrowserSiteGate(host))
	mountBrowserFamily(reg, func(callCtx context.Context, call tools.ToolCall) (tools.ToolResult, error) {
		callCtx = tools.WithOriginFallback(callCtx, origin)
		if usesHeadlessBrowser(tools.ExecutionContextFrom(callCtx)) {
			return headless.Dispatch(callCtx, call)
		}
		return family.Dispatch(callCtx, call)
	})
	// web_fetch loads pages in its own windowless browser on this same CEF host
	// (isolated in-memory profile); it registers wherever the browser engine does.
	siteRules := func(ctx context.Context, agent, rawURL string) error {
		if b.egress == nil {
			return errors.New("egress: no guard is wired, so the destination cannot be checked")
		}
		return b.egress.CheckURL(ctx, agent, rawURL)
	}
	fetchHandler := webfetch.Handler(cefFetchOpener{host: host, log: b.log, wiring: b}, siteRules)
	reg.MustMountFamily(tools.BrowserFamily, tools.Member{Implicit: "fetch_page", Def: webfetch.Definition(), Handler: func(callCtx context.Context, call tools.ToolCall) (tools.ToolResult, error) {
		return fetchHandler(tools.WithOriginFallback(callCtx, origin), call)
	}})
	if b.webSearch != nil {
		// Replaces the web_search registered before the browser existed.
		reader := cefFetchOpener{host: host, log: b.log, wiring: b, script: toolswebsearch.DuckDuckGoReader}
		search := b.webSearch(func(ctx context.Context, callID, rawURL string) (string, error) {
			return webfetch.Read(ctx, reader, siteRules, callID, rawURL)
		})
		reg.RegisterRich(toolswebsearch.Definition(), func(callCtx context.Context, call tools.ToolCall) (tools.ToolResult, error) {
			return search(tools.WithOriginFallback(callCtx, origin), call)
		})
	}

	return nil
}

// mountBrowserFamily mounts the browser member alone; fetch_page is a second mount that the stdio MCP server never makes.
func mountBrowserFamily(reg *tools.Registry, handler tools.RichHandler) {
	reg.MustMountFamily(tools.BrowserFamily, tools.Member{Def: browsertools.FamilyDefinition(), Handler: handler})
}
