package onboardinglocal

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"

	"github.com/jeffpierce/gormlin/internal/jobprocess"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type installObservation struct {
	platform, state, cause, minimumOS, appPath string
	place                                      string // where the installed Ollama is, in the person's words
	available                                  bool
	effects                                    []string
}

type platformInstaller interface {
	observe(context.Context, *Manager, *operation) installObservation
	install(context.Context, *Manager, *operation) error
	start(context.Context, *Manager, *operation, string) error
}

func runOwnedCommand(ctx context.Context, m *Manager, op *operation, executable string, args ...string) ([]byte, error) {
	output, _, err := runOwnedCommandWithCreation(ctx, m, op, executable, args...)
	return output, err
}

func runOwnedCommandWithCreation(ctx context.Context, m *Manager, op *operation, executable string, args ...string) ([]byte, bool, error) {
	return runOwnedCommandForCleanup(ctx, m, op, "", executable, args...)
}

func runOwnedCommandForCleanup(ctx context.Context, m *Manager, op *operation, cleanupPath, executable string, args ...string) ([]byte, bool, error) {
	if op == nil {
		if !m.beginOwnedWork() {
			return nil, false, &Error{Cause: "host_shutting_down"}
		}
		defer m.wg.Done()
	}
	var output boundedOutput
	process, err, created := m.launchOwned(ctx, op, cleanupPath, seam.JobProcessSpec{Executable: executable, Args: args}, output.write)
	if process == nil {
		return output.bytes(), created, err
	}
	if err != nil {
		_, cleanupErr, settled := m.settleProcess(op, process, true)
		if !settled {
			return output.bytes(), true, errors.Join(err, cleanupErr)
		}
		return output.bytes(), true, err
	}
	exit, waitErr := process.Wait(ctx)
	_, cleanupErr, settled := m.settleProcess(op, process, waitErr != nil || !exit.RootExited || !exit.GroupEmpty)
	if !settled {
		return output.bytes(), true, errors.Join(waitErr, cleanupErr)
	}
	if waitErr != nil {
		if ctx.Err() != nil {
			return output.bytes(), true, ctx.Err()
		}
		return output.bytes(), true, waitErr
	}
	if !exit.RootExited || !exit.GroupEmpty {
		return output.bytes(), true, errors.New("owned process group did not settle")
	}
	if !exit.OutputDrainComplete {
		return output.bytes(), true, errors.New("owned process output drain did not complete")
	}
	if exit.RootExitCode == nil {
		return output.bytes(), true, errors.New("owned process exit code was not observed")
	}
	if exit.RootExitCode != nil && *exit.RootExitCode != 0 {
		return output.bytes(), true, fmt.Errorf("owned process exited with status %d", *exit.RootExitCode)
	}
	return output.bytes(), true, nil
}

func startOwnedCommand(ctx context.Context, m *Manager, op *operation, executable string, args ...string) error {
	return startOwnedCommandWithEnv(ctx, m, op, executable, nil, args...)
}

func startOwnedCommandWithEnv(ctx context.Context, m *Manager, op *operation, executable string, env []string, args ...string) error {
	var output boundedOutput
	process, err, _ := m.launchOwned(ctx, op, "", seam.JobProcessSpec{Executable: executable, Args: args, Env: env}, output.write)
	if process == nil {
		return err
	}
	if err != nil {
		_, cleanupErr, settled := m.settleProcess(op, process, true)
		if !settled {
			return errors.Join(err, cleanupErr)
		}
		return err
	}
	if ctx.Err() != nil {
		_, cleanupErr, settled := m.settleProcess(op, process, true)
		if !settled {
			return errors.Join(ctx.Err(), cleanupErr)
		}
		return ctx.Err()
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		_, _, _ = m.settleProcess(op, process, true)
		return &Error{Cause: "host_shutting_down"}
	}
	m.wg.Add(1)
	m.mu.Unlock()
	go func() {
		defer m.wg.Done()
		exit, waitErr := process.Wait(context.Background())
		_, cleanupErr, settled := m.settleProcess(op, process, false)
		m.mu.Lock()
		intentional := m.closed || (op != nil && op.cancelRequested)
		m.mu.Unlock()
		if !intentional && (waitErr != nil || !settled || !exit.GroupEmpty || !exit.OutputDrainComplete || exit.RootExitCode == nil || *exit.RootExitCode != 0) {
			var exitCode any
			if exit.RootExitCode != nil {
				exitCode = *exit.RootExitCode
			}
			m.log.Warn("owned Ollama serve process ended with an error", "effect", "the local model server stopped; pulls and local chat fail until it is started again", "operation_id", operationID(op), "root_exit_code", exitCode, "cleanup_unconfirmed", !settled, "cleanup_error", cleanupErr)
		}
		if !intentional {
			m.changedGlobal() // the setup page and Admin no longer show it as running
		}
	}()
	return nil
}

func (m *Manager) launcher() seam.JobProcessLauncher {
	if m.processLauncher != nil {
		return m.processLauncher
	}
	return jobprocess.NewWithLogger(m.log)
}

func operationID(op *operation) string {
	if op == nil {
		return ""
	}
	return op.id
}

type boundedOutput struct {
	mu   sync.Mutex
	data []byte
}

func (b *boundedOutput) write(_ seam.JobOutputSource, chunk []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	const maxOutput = 64 << 10
	if len(b.data) < maxOutput {
		remaining := maxOutput - len(b.data)
		if len(chunk) > remaining {
			chunk = chunk[:remaining]
		}
		b.data = append(b.data, chunk...)
	}
}

func (b *boundedOutput) bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.data...)
}

func setupEndpoint(endpoint string) (*url.URL, string, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Opaque != "" {
		return nil, "invalid", &Error{Cause: "invalid_endpoint", Message: "The configured Ollama endpoint is invalid."}
	}
	host := strings.ToLower(parsed.Hostname())
	address := net.ParseIP(host)
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || (address != nil && address.IsLoopback()) {
		return parsed, "local", nil
	}
	return parsed, "external", nil
}

func endpointPath(endpoint *url.URL, path string) *url.URL {
	copy := *endpoint
	copy.Path = strings.TrimRight(copy.Path, "/") + path
	return &copy
}
