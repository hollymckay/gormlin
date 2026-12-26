//go:build darwin || linux

package cef

func (h *Host) prepareBrowserPane(_ Handle, _ Rect, rect Rect, _ bool) (Rect, error) {
	return rect, nil
}
func (h *Host) noteBrowserPaneHidden(Handle) {}
