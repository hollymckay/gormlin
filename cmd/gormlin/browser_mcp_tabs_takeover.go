package main

// browser_mcp_tabs_takeover.go covers active takeover targets.

// The session lock keeps a close from passing admission between lookup and handover.
func (s *browserMCPSession) takeoverTabLocked(target takeoverTarget) (*browserMCPTab, error) {
	if target.session == string(s.id) {
		for _, tab := range s.tabs {
			if tab.label == target.tab && tab.family != nil && !tab.closing && !tab.lost() {
				return tab, nil
			}
		}
	}
	return nil, errBrowserMCPTakeoverUnavailable
}

func (s *browserMCPSession) takeoverPage(target takeoverTarget) (headlessPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tab, err := s.takeoverTabLocked(target)
	if err != nil {
		return headlessPage{}, err
	}
	return tab.sib.page, nil
}
