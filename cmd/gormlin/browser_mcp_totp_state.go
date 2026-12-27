package main

// browser_mcp_totp_state.go covers authenticator view persistence.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/jeffpierce/gormlin/internal/tools"
)

func browserMCPTOTPRefusal(left time.Duration) (tools.ToolResult, error) {
	wait := "while a code is being typed; retry in a few seconds"
	if left > 0 {
		wait = fmt.Sprintf("for %d s more after a TOTP fill", browserMCPTOTPSeconds(left))
	}
	return tabRefusal("browser MCP: this browser shows no page " + wait + "; only close_tab, navigate and click_selector run until then")
}

func browserMCPTOTPSeconds(d time.Duration) int64 {
	return int64((d + time.Second - 1) / time.Second)
}

// load reads the stored end once per claim; a session with a lease holds the profile lock, so no other connection still writes it.
func (v *browserMCPTOTPView) load() {
	v.session.mu.Lock()
	lease := v.session.lease
	v.session.mu.Unlock()
	if lease == nil || lease.profile == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if lease == v.loaded {
		return
	}
	v.loaded = lease
	now := v.mono()
	if end := now.Add(browserMCPTOTPStored(lease.profile.root, v.now())); end.After(v.until) {
		if !v.closing && !v.until.After(now) {
			v.warned = false
		}
		v.until = end
	}
}

// browserMCPTOTPStored is how long root's view stays closed; a file that cannot be read closes it for the longest time.
func browserMCPTOTPStored(root string, now time.Time) time.Duration {
	path := filepath.Join(root, browserMCPTOTPClosedName)
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > 20 {
		return browserMCPTOTPClosedMax
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return browserMCPTOTPClosedMax
	}
	end, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil {
		return browserMCPTOTPClosedMax
	}
	return min(max(time.Unix(end, 0).Sub(now), 0), browserMCPTOTPClosedMax)
}

// store writes the view's end under the profile lock; end 0 removes it.
func (v *browserMCPTOTPView) store(claim *browserMCPProfileClaim, end int64) error {
	claim.totpMu.Lock()
	defer claim.totpMu.Unlock()
	if !claim.admitTOTP() {
		return errors.New("the profile is closing")
	}
	defer claim.endTOTP()
	path := filepath.Join(claim.root, browserMCPTOTPClosedName)
	if end == 0 {
		return os.Remove(path)
	}
	tmp, err := os.OpenFile(path+".tmp", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = tmp.WriteString(strconv.FormatInt(end, 10))
	if err := errors.Join(err, tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		return err
	}
	return syncBrowserMCPDir(claim.root)
}

// shut refuses new calls and waits for the admitted ones; on success the caller must open or keep the view with release.
func (v *browserMCPTOTPView) shut(ctx context.Context) (tools.ToolResult, bool) {
	v.mu.Lock()
	if left := v.until.Sub(v.mono()); left > 0 || v.closing {
		v.mu.Unlock()
		refusal, _ := browserMCPTOTPRefusal(left)
		return refusal, false
	}
	v.closing = true
	v.warned = false
	var idle chan struct{}
	if v.running > 0 {
		idle = make(chan struct{})
		v.idle = idle
	}
	v.mu.Unlock()
	if idle == nil {
		return tools.ToolResult{}, true
	}
	select {
	case <-idle:
		return tools.ToolResult{}, true
	case <-v.after(browserMCPTOTPDrain):
	case <-ctx.Done():
	}
	v.release()
	refusal, _ := tabRefusal("browser MCP: another call on this browser has not finished, so nothing was typed; retry after it answers")
	return refusal, false
}

func (v *browserMCPTOTPView) release() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.closing, v.idle = false, nil
}

func (v *browserMCPTOTPView) closeUntil(until time.Time) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.until = until
}
