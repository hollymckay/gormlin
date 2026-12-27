package main

// browser_mcp_tabs_popups.go covers tab popup cleanup.

type tabPopupKey struct{}

type tabPopup struct {
	source interface{ takePopups() uint64 }
}

// takenPopups is a count already taken from its tab, handed on as a reply's source.
type takenPopups uint64

func (n takenPopups) takePopups() uint64 { return uint64(n) }

// dropPopups takes every open tab's count and tells it to nobody.
func (s *browserMCPSession) dropPopups() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, tab := range s.tabs {
		if tab.family == nil {
			continue
		}
		if source, ok := tab.sib.page.host.(interface{ takePopups() uint64 }); ok {
			source.takePopups()
		}
	}
}
