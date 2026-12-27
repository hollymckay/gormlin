package main

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

// listToolTabs is the agent's view of the tab strip, in display order.
func (b *browserWiring) listToolTabs() browsertools.TabList {
	b.mu.Lock()
	defer b.mu.Unlock()
	list := browsertools.TabList{TargetID: b.targetID, Generation: b.generation, ActiveTabID: b.activeTabID, Tabs: []browsertools.TabInfo{}}
	// A secure tab is not listed at all, and as the active tab it is not named:
	// the agent sees no id, URL or title for it.
	if active := b.activeTabLocked(); active != nil && active.Secure {
		list.ActiveTabID = ""
	}
	for _, handle := range b.tabOrder {
		if tab := b.tabs[handle]; tab != nil && !tab.Secure {
			if tab.Private && !tab.AgentReadable {
				list.Tabs = append(list.Tabs, browsertools.TabInfo{ID: tab.ID, Active: tab.ID == b.activeTabID})
				continue
			}
			list.Tabs = append(list.Tabs, browsertools.TabInfo{ID: tab.ID, URL: tab.URL, Title: tab.agentTitle(),
				Loading: tab.Loading, Pinned: tab.Pinned, Active: tab.ID == b.activeTabID, Dialog: b.toolDialogLocked(tab.ID)})
		}
	}
	return list
}

// switchToolTab and closeToolTab run the same tab owner the operator's strip
// uses; the context already carries the ownership guard and target binding the
// browser mutation admission stamped.
func (b *browserWiring) switchToolTab(ctx context.Context, tabID string) browsertools.TabChangeReceipt {
	r := b.toolTabReceipt(ctx, "switch_tab", tabID)
	ctx, err := b.prepareDeferredSwitch(ctx, tabID)
	if err == nil {
		err = b.switchTab(ctx, tabID)
	}
	if err != nil {
		r.Outcome, r.ErrorCode, r.Error = "rejected", "tab_switch_failed", err.Error()
	}
	return b.settleToolTab(r)
}

// closeToolTab asks the page like the operator's close does, then reports what
// the page did within a bounded wait (awaitToolTabClose): done when it closed,
// pending when it asks first (its dialog is in list_tabs for handle_dialog).
func (b *browserWiring) closeToolTab(ctx context.Context, tabID string) browsertools.TabChangeReceipt {
	r := b.toolTabReceipt(ctx, "close_tab", tabID)
	navigation, err := b.closeTab(ctx, tabID)
	if err != nil {
		r.Outcome, r.ErrorCode, r.Error = "rejected", "tab_close_failed", err.Error()
	}
	r.Navigation = navigation
	if navigation != nil {
		r.Outcome, r.ErrorCode, r.Error = navigation.Outcome, navigation.ErrorCode, navigation.Error
	}
	if err == nil && navigation == nil {
		b.awaitToolTabClose(ctx, tabID, &r)
	}
	return b.settleToolTab(r)
}

func (b *browserWiring) toolTabReceipt(ctx context.Context, action, tabID string) browsertools.TabChangeReceipt {
	execution := tools.ExecutionContextFrom(ctx)
	return browsertools.TabChangeReceipt{OperationID: seam.NewOpaqueID(), ParentOperationID: execution.OperationID,
		ToolCallID: execution.ToolCallID, ConfigRevision: execution.ConfigRevision, Action: action, TabID: tabID, Outcome: "done"}
}

func (b *browserWiring) settleToolTab(r browsertools.TabChangeReceipt) browsertools.TabChangeReceipt {
	b.mu.Lock()
	r.ActiveTabID = b.activeTabID
	b.mu.Unlock()
	b.log.Info("browser tool tab change", "module", "browser", "receipt", true,
		"operation_id", r.OperationID, "parent_operation_id", r.ParentOperationID, "tool_call_id", r.ToolCallID,
		"config_revision", r.ConfigRevision, "action", r.Action, "tab_id", r.TabID, "outcome", r.Outcome,
		"error_code", r.ErrorCode, "error", r.Error, "active_tab_id", r.ActiveTabID)
	return r
}
