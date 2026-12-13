package onboardinglocal

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Setup is admitted only for the operator the host endpoint identifies; the
// unqualified entry points refuse every caller.
const setupTestPrincipal seam.OpaqueID = "operator-fixture"

// bindSetupJobs binds a durable jobs home the way the host does before it
// offers setup. A setup command has no transient fallback. Register this
// before the manager's own cleanup so the manager closes first.
func bindSetupJobs(t *testing.T, manager *Manager) {
	t.Helper()
	files, err := filestore.New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	store := jobfiles.New(files, nil)
	t.Cleanup(func() { _ = store.Close() })
	if err := manager.SetSetupJobStore(store); err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableSetupJobLifecycle(); err != nil {
		t.Fatal(err)
	}
}

func startSetup(manager *Manager, commandID string, consent seam.LocalModelSetupConsent) (seam.LocalModelSnapshot, error) {
	return manager.StartEmbeddingSetupForPrincipal(context.Background(), setupTestPrincipal, commandID, consent)
}

func readSetup(manager *Manager, operationID string) (seam.LocalModelSnapshot, error) {
	return manager.ReadSetupForPrincipal(context.Background(), setupTestPrincipal, operationID)
}

// setupOperation finds a live setup operation by the operator's command id;
// live setup operations are keyed by their durable job id.
func setupOperation(manager *Manager, commandID string) *operation {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	return manager.ops[setupJobID(setupTestPrincipal, commandID)]
}

// This client is installed at construction, before any Manager exists. It
// cannot open a socket even if a future fixture invokes a client too early.
type setupDenyNetwork struct{}

func (setupDenyNetwork) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("test network denied")
}

type setupSyntheticTransport struct {
	unreachable atomic.Bool
	remote      atomic.Bool
	present     atomic.Bool
	pulls       atomic.Int32
}

func (f *setupSyntheticTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if f.unreachable.Load() {
		return &http.Response{StatusCode: 404, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("synthetic unavailable")), Request: r}, nil
	}
	body := `{"models":[]}`
	if r.URL.Path == "/api/tags" && f.remote.Load() {
		body = `{"models":[{"name":"embed:latest","digest":"sha256:remote","remote_model":"embed","remote_host":"https://example.invalid"}]}`
	} else if r.URL.Path == "/api/tags" && f.present.Load() {
		body = `{"models":[{"name":"embed:latest","digest":"sha256:fixture"}]}`
	} else if r.URL.Path == "/api/pull" {
		f.pulls.Add(1)
		f.present.Store(true)
		body = "{\"status\":\"success\"}\n"
	}
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

type setupSyntheticInstaller struct {
	installs atomic.Int32
	failure  error
}

func (*setupSyntheticInstaller) observe(context.Context, *Manager, *operation) installObservation {
	return installObservation{platform: "linux", state: "missing", available: true}
}
func (f *setupSyntheticInstaller) install(context.Context, *Manager, *operation) error {
	f.installs.Add(1)
	return f.failure
}
func (*setupSyntheticInstaller) start(context.Context, *Manager, *operation, string) error {
	return nil
}

func setupSyntheticManager(t *testing.T) (*Manager, *setupSyntheticTransport, *setupSyntheticInstaller, seam.LocalModelSetupConsent) {
	t.Helper()
	transport, installer := &setupSyntheticTransport{}, &setupSyntheticInstaller{}
	deny := &http.Client{Transport: setupDenyNetwork{}}
	manager := newManager(context.Background(), nil, nil, deny, deny)
	manager.client = &http.Client{Transport: transport}
	manager.downloadClient = &http.Client{Transport: transport}
	manager.installer = installer
	consent := seam.LocalModelSetupConsent{Action: "pull", ConfigRevision: 7, Endpoint: "http://127.0.0.1:11434", Model: "embed"}
	manager.SetEmbeddingSetupConfig(func(context.Context) (uint64, string, string, error) { return 7, consent.Endpoint, consent.Model, nil })
	bindSetupJobs(t, manager)
	t.Cleanup(manager.Close)
	return manager, transport, installer, consent
}

func setupSyntheticWait(t *testing.T, manager *Manager, id string) seam.LocalModelOperation {
	t.Helper()
	op := setupOperation(manager, id)
	if op == nil {
		t.Fatal("operation not found")
	}
	select {
	case <-op.done:
	case <-time.After(3 * time.Second):
		t.Fatal("operation did not settle")
	}
	manager.mu.Lock()
	result := op.view
	manager.mu.Unlock()
	return result
}

func TestSetupReachableDaemonSkipsInstall(t *testing.T) {
	manager, transport, installer, consent := setupSyntheticManager(t)
	if _, err := startSetup(manager, "reachable", consent); err != nil {
		t.Fatal(err)
	}
	result := setupSyntheticWait(t, manager, "reachable")
	if result.Status != "succeeded" || transport.pulls.Load() != 1 || installer.installs.Load() != 0 {
		t.Fatalf("result=%+v pulls=%d installs=%d", result, transport.pulls.Load(), installer.installs.Load())
	}
}

func TestSetupRemoteRowDoesNotPull(t *testing.T) {
	manager, transport, installer, consent := setupSyntheticManager(t)
	transport.remote.Store(true)
	snapshot, err := readSetup(manager, "")
	if err != nil || snapshot.SetupState.EmbeddingState != "remote" || snapshot.SetupState.Digest != "" {
		t.Fatalf("remote state=%+v err=%v", snapshot.SetupState, err)
	}
	if _, err := startSetup(manager, "remote", consent); err != nil {
		t.Fatal(err)
	}
	result := setupSyntheticWait(t, manager, "remote")
	if result.Status != "failed" || result.Cause != "embedding_remote" || transport.pulls.Load() != 0 || installer.installs.Load() != 0 {
		t.Fatalf("result=%+v", result)
	}
}

func TestSetupChangedActionDoesNotInstall(t *testing.T) {
	manager, transport, installer, consent := setupSyntheticManager(t)
	transport.unreachable.Store(true)
	if _, err := startSetup(manager, "changed", consent); err != nil {
		t.Fatal(err)
	}
	result := setupSyntheticWait(t, manager, "changed")
	if result.Status != "failed" || result.Cause != "setup_changed" || installer.installs.Load() != 0 || transport.pulls.Load() != 0 {
		t.Fatalf("result=%+v", result)
	}
}

func TestSetupInstallerCauseRetained(t *testing.T) {
	manager, transport, installer, consent := setupSyntheticManager(t)
	transport.unreachable.Store(true)
	installer.failure = &Error{Cause: "installer_signature_invalid", Message: "signature check failed"}
	consent.Action = "install"
	if _, err := startSetup(manager, "signature", consent); err != nil {
		t.Fatal(err)
	}
	result := setupSyntheticWait(t, manager, "signature")
	if result.Status != "failed" || result.Cause != "installer_signature_invalid" || installer.installs.Load() != 1 {
		t.Fatalf("result=%+v", result)
	}
}

// The click names only the action; the host sets up the configured target
// even when the page showed an older one (gormlin:154 S2-35).
func TestSetupResolvesCurrentTarget(t *testing.T) {
	manager, _, installer, consent := setupSyntheticManager(t)
	_, err := startSetup(manager, "current", seam.LocalModelSetupConsent{Action: consent.Action})
	if err != nil {
		t.Fatal(err)
	}
	result := setupSyntheticWait(t, manager, "current")
	if result.Model != consent.Model || result.ConfigRevision != consent.ConfigRevision || result.Cause == "setup_changed" || installer.installs.Load() != 0 {
		t.Fatalf("result=%+v", result)
	}
}

// With a provider account as the embedder, the configured model is that
// provider's (accounts/fireworks/models/qwen3-embedding-8b, observed
// 2026-12-12 21:34 PST). Before this rule, setup looked for it on the local
// Ollama and reported embedding_missing with a Pull offer. Now setup refuses with its own cause,
// and nothing is pulled or installed.
func TestSetupRefusesWhenAProviderAccountEmbeds(t *testing.T) {
	manager, transport, installer, consent := setupSyntheticManager(t)
	manager.SetEmbeddingSetupConfig(func(context.Context) (uint64, string, string, error) {
		return 0, "", "", ErrEmbeddingAccountSelected
	})
	_, err := startSetup(manager, "account", consent)
	var typed *Error
	if !errors.As(err, &typed) || typed.Cause != "embedding_account_selected" {
		t.Fatalf("start err = %v, want cause embedding_account_selected", err)
	}
	if transport.pulls.Load() != 0 || installer.installs.Load() != 0 {
		t.Fatalf("pulls=%d installs=%d, want none", transport.pulls.Load(), installer.installs.Load())
	}
}
