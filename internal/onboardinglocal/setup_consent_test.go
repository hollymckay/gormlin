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
	// The transport is synthetic, but op.done also waits for real job-file
	// writes. Windows CI took 4.96s to record a correct remote refusal.
	const settleLimit = 10 * time.Second
	select {
	case <-op.done:
	case <-time.After(settleLimit):
		t.Fatalf("setup %q did not settle within %s", id, settleLimit)
	}
	manager.mu.Lock()
	result := op.view
	manager.mu.Unlock()
	return result
}

// Connecting an AI service while setup runs is another setting: it moves the settings revision and must not stop setup.
func TestSetupGoesOnWhileOtherSettingsChange(t *testing.T) {
	manager, transport, _, consent := setupSyntheticManager(t)
	var revision atomic.Uint64
	manager.SetEmbeddingSetupConfig(func(context.Context) (uint64, string, string, error) {
		return revision.Add(1), consent.Endpoint, consent.Model, nil
	})
	if _, err := startSetup(manager, "moving", consent); err != nil {
		t.Fatal(err)
	}
	if result := setupSyntheticWait(t, manager, "moving"); result.Status != "succeeded" || transport.pulls.Load() != 1 {
		t.Fatalf("setup ended %+v after %d pulls", result, transport.pulls.Load())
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
