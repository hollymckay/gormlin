package main

// headless_root_child_test.go covers root subprocess fixtures.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

const (
	// headlessRootChildEnv names the shared state root a re-executed test binary boots against.
	headlessRootChildEnv = "GORMLIN_TEST_HEADLESS_ROOT_STATE"
	// headlessRootReplyBound bounds one child's boot through its two replies, and its exit after stdin closes.
	headlessRootReplyBound = 30 * time.Second
)

// headlessRootName is the allocator's exact name: the decimal pid and 16 lowercase hex digits.
var headlessRootName = regexp.MustCompile(`^([1-9][0-9]*)-[0-9a-f]{16}$`)

// profileStopReceipt is the CPU profile's closing receipt when the release stopped it.
var profileStopReceipt = regexp.MustCompile(`stage=cpu-profile path=\S+ seconds=3600 reason=stopped close_error=<nil>`)

// headlessRootChild is one re-executed `--no-window --browser-mcp` boot with its stdin held open.
type headlessRootChild struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	lines   chan string
	stderr  *lockedBuffer
	done    chan struct{} // closed once Wait has returned waitErr
	waitErr error
}

func startHeadlessRootChild(t *testing.T, state, home string) *headlessRootChild {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHeadlessRootPerProcess$")
	cmd.Env = append(os.Environ(), headlessRootChildEnv+"="+state, "HOME="+home,
		"XDG_CONFIG_HOME="+filepath.Join(home, "config"), "XDG_DATA_HOME="+filepath.Join(home, "data"),
		"XDG_CACHE_HOME="+filepath.Join(home, "cache"), "XDG_STATE_HOME="+filepath.Join(home, "xdg-state"))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	child := &headlessRootChild{cmd: cmd, stdin: stdin, lines: make(chan string, 8), stderr: &lockedBuffer{}, done: make(chan struct{})}
	cmd.Stderr = child.stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	go func() {
		// Wait runs only after the stdout read has ended, because Wait closes the pipe.
		defer func() { child.waitErr = cmd.Wait(); close(child.done) }()
		defer close(child.lines)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 0, 64<<10), 1<<20) // one reply line is at most 1 MiB here
		for scanner.Scan() {
			child.lines <- scanner.Text()
		}
	}()
	t.Cleanup(func() {
		_ = stdin.Close()
		go func() { // unread replies must not block the reader that reaps the child
			for range child.lines {
			}
		}()
		select {
		case <-child.done:
		case <-time.After(headlessRootReplyBound):
			_ = cmd.Process.Kill()
			<-child.done
		}
	})
	return child
}

// answers reads the initialize and tools/list replies; "" means both came as
// the sole-browser-tool server's results, else it names what the child did instead.
func (c *headlessRootChild) answers(by time.Time) string {
	deadline := time.After(time.Until(by)) // one bound shared by both children, read once per child
	for want := 1; want <= 2; want++ {
		select {
		case line, ok := <-c.lines:
			if !ok {
				status := "still running"
				select {
				case <-c.done:
					status = fmt.Sprintf("exit %v", c.waitErr)
				case <-deadline:
				}
				return fmt.Sprintf("closed stdout (%s) before reply %d; refusal: %s", status, want, c.headlessRootRefusal())
			}
			var reply headlessRootReply
			if err := json.Unmarshal([]byte(line), &reply); err != nil || reply.ID != want || reply.Error != nil {
				return fmt.Sprintf("reply %d is not a result for id %d (%d bytes)", want, want, len(line))
			}
			if want == 1 && reply.Result.ServerInfo.Name != browserMCPServerName {
				return fmt.Sprintf("initialize answered by %q, want %q", reply.Result.ServerInfo.Name, browserMCPServerName)
			}
			if want == 2 && (len(reply.Result.Tools) != 1 || reply.Result.Tools[0].Name != browsertools.FamilyName) {
				return fmt.Sprintf("tools/list = %+v, want only %q without image wiring", reply.Result.Tools, browsertools.FamilyName)
			}
		case <-deadline:
			return fmt.Sprintf("no reply %d within %s; stderr tail: %s", want, headlessRootReplyBound, c.headlessRootRefusal())
		}
	}
	return ""
}

// headlessRootRefusal is the child's stderr line that names its boot failure, or its last 512 bytes.
func (c *headlessRootChild) headlessRootRefusal() string {
	text := c.stderr.String()
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "boot failed") {
			return line
		}
	}
	if len(text) > 512 {
		text = text[len(text)-512:]
	}
	return text
}

type headlessRootReply struct {
	ID     int `json:"id"`
	Result struct {
		ServerInfo struct {
			Name string `json:"name"`
		} `json:"serverInfo"`
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	} `json:"result"`
	Error *struct {
		Code int `json:"code"`
	} `json:"error"`
}
