package main

// Each tab admits mutations only in agent state; reads and screenshots need no input ownership.

import (
	"context"
	"errors"
	"os"
	"sync"

	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

// errBrowserMCPOperator is the plain cause of an operator-state refusal; it names no secret, URL, ticket or operator.
var errBrowserMCPOperator = errors.New("the operator holds the browser, so input actions are refused until control returns to the agent")

// Operator state and marks belong to one tab, never to its shared origin.
type browserMCPGate struct {
	textRoot *os.Root
	mu       sync.Mutex
	operator bool   // true from enterOperator until returnToAgent
	mark     string // the person's pending control that moved the page; "" is none
}

// enterOperator refuses every later admission; a call admitted before it returns still runs to completion.
func (g *browserMCPGate) enterOperator() {
	g.mu.Lock()
	g.operator = true
	g.mu.Unlock()
}

// returnToAgent admits later mutations again.
func (g *browserMCPGate) returnToAgent() {
	g.mu.Lock()
	g.operator = false
	g.mu.Unlock()
}

// markOperator records the person's control for this tab's next call to take once.
func (g *browserMCPGate) markOperator(control string) {
	g.mu.Lock()
	g.mark = control
	g.mu.Unlock()
}

// admit checks the state under the transition lock, so a transition that completed before admit refuses it and one that completes after it does not.
func (g *browserMCPGate) admit() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.operator {
		return errBrowserMCPOperator
	}
	return nil
}

// takeMark is the family's TakeOperatorMark: any call, read or mutation, takes and clears the pending mark.
func (g *browserMCPGate) takeMark(context.Context, string, bool) (string, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	control := g.mark
	g.mark = ""
	return control, control != ""
}

// Copy ports, not the lastRead lock, so each tab retains its own page_changed history.
func (g *browserMCPGate) family(base *browsertools.Family) *browsertools.Family {
	admit := base.AdmitMutation
	return &browsertools.Family{
		Document:            base.Document,
		GuardFileNavigation: base.GuardFileNavigation,
		SiteBlocks:          base.SiteBlocks,
		TextFileRoot:        g.textRoot,
		AdmitMutation: func(ctx context.Context, action string) (context.Context, error) {
			if admit == nil {
				return ctx, errors.New("browser ownership authority unavailable")
			}
			guarded, err := admit(ctx, action)
			if err != nil {
				return guarded, err
			}
			return guarded, g.admit()
		},
		TakeOperatorMark: g.takeMark,
		ReadHostSnapshot: base.ReadHostSnapshot,
		Navigation:       base.Navigation,
		NewTab:           base.NewTab,
		ListTabs:         base.ListTabs,
		SwitchTab:        base.SwitchTab,
		CloseTab:         base.CloseTab,
		AnswerDialog:     base.AnswerDialog,
		Host:             base.Host,
		DOM:              base.DOM,
		Objects:          base.Objects,
		Policy:           base.Policy,
		GuardTarget:      base.GuardTarget,
		BeginAction:      base.BeginAction,
		Snapshots:        base.Snapshots,
	}
}
