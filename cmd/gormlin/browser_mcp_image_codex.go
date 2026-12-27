package main

// browser_mcp_image_codex.go -- generate_image's one Codex turn: the managed
// route it needs, the request it sends, and the media store that keeps the
// images the turn draws. Codex's own text, paths and errors stay inside this
// file: the caller and the server log get fixed sentences and codes only.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"log/slog"
	"strings"
	"sync"

	_ "golang.org/x/image/webp"

	"github.com/jeffpierce/gormlin/internal/credentialauthority"
	"github.com/jeffpierce/gormlin/internal/provider/codex/managedprocess"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	// browserMCPImageRouteType is the managed Codex app-server route under the ChatGPT sign-in; no other route generates.
	browserMCPImageRouteType seam.OpaqueID = "RT-OPENAI-SUBSCRIPTION-APPSERVER"
	// browserMCPImageMaxEvents bounds the stream events one turn may emit into the discarding sink.
	browserMCPImageMaxEvents = 4096
	browserMCPImageConfigure = "generate_image: managed Codex is not configured for images here; configure a managed Codex binding signed in to ChatGPT, with its prepared credential, and retry."
)

// browserMCPImageTypes are the sniffed formats kept, with their MIME type and file extension.
var browserMCPImageTypes = map[string][2]string{"png": {"image/png", "png"}, "jpeg": {"image/jpeg", "jpg"},
	"gif": {"image/gif", "gif"}, "webp": {"image/webp", "webp"}}

// browserMCPImageCodex is the managed Codex route a composition supplies: the
// binding, its native home, the prepared credential view and the handle the
// turn presents, and the adapter factory, which is given only the binding and
// admission browserMCPImageCodexReady checked, so in production it is
// codex.NewManagedWithBroker(binding, home, broker, admission, log) over them.
type browserMCPImageCodex struct {
	Binding    seam.BindingCoordinate
	Home       seam.NativeHomeAffinity
	Prepared   credentialauthority.PreparedBindingView
	Credential seam.CredentialHandle
	Adapter    func(binding seam.BindingCoordinate, admission managedprocess.Admission, log *slog.Logger) (browserMCPImageAdapter, error)
}

// browserMCPImageAdapter is the part of codex.ManagedAdapter one turn uses: the binding and the account home it is bound to, and Dispatch.
type browserMCPImageAdapter interface {
	BindingID() seam.OpaqueID
	seam.NativeHomeProvider
	Dispatch(context.Context, seam.DispatchRequest, seam.StreamSink) (seam.DispatchOutcome, error)
}

// browserMCPImageStaged is one image kept for publication: sniffed bytes and their type.
type browserMCPImageStaged struct {
	data []byte
	mime string
	ext  string
}

// browserMCPImageCodexReady applies, before any reservation, the admission
// codex.ManagedAdapter applies at construction and dispatch
// (internal/provider/codex/managed_adapter.go#managedCredentialMatchesRequest):
// a managed native-agent binding on the ChatGPT app-server route, the
// binding's own account home, prepared and presented credentials that are
// both seam.CodexProtocolCredential of one reference, generation,
// subscription class and nonempty source, and an adapter constructed from that
// binding and prepared view and reporting that binding and home.
func browserMCPImageCodexReady(c *browserMCPImageCodex, log *slog.Logger) (browserMCPImageAdapter, error) {
	configure := errors.New(browserMCPImageConfigure)
	if c == nil || c.Adapter == nil {
		return nil, configure
	}
	b := c.Binding
	if b.ModelBindingID == "" || b.AccountID == "" || b.RouteInstanceID == "" || b.RouteTypeID != browserMCPImageRouteType ||
		b.RouteGeneration <= 0 || b.VendorModelID == "" || b.ExecutionMode != seam.ExecutionModeNativeAgent {
		return nil, configure
	}
	if c.Home.Validate() != nil || c.Home.AccountID != b.AccountID {
		return nil, configure
	}
	p := c.Prepared
	expected, okExpected := p.Credential.(seam.CodexProtocolCredential)
	presented, okPresented := c.Credential.(seam.CodexProtocolCredential)
	if !okExpected || !okPresented || expected == nil || presented == nil ||
		p.CredentialReference == "" || p.CredentialGeneration <= 0 || p.ExpectedAuthClass != seam.AuthClassSubscriptionOAuth ||
		expected.ReferenceID() != p.CredentialReference || expected.Generation() != p.CredentialGeneration ||
		expected.AuthClass() != seam.AuthClassSubscriptionOAuth || expected.SourceIdentity() == "" ||
		presented.ReferenceID() != p.CredentialReference || presented.Generation() != p.CredentialGeneration ||
		presented.AuthClass() != seam.AuthClassSubscriptionOAuth || presented.SourceIdentity() != expected.SourceIdentity() {
		return nil, configure
	}
	admission := managedprocess.Admission{AccountID: b.AccountID, Binding: p}
	adapter, err := c.Adapter(b, admission, browserMCPImageDispatchLog(log))
	if err != nil || adapter == nil || adapter.BindingID() != b.ModelBindingID || adapter.NativeHomeAffinity() != c.Home {
		return nil, configure
	}
	return adapter, nil
}

// browserMCPImageDispatch drives one fresh Codex turn on the plan tier
// (read-only sandbox, every native approval denied) with no host tools, a
// continuation that authorizes nothing remote, and a sink that keeps no
// event. It returns the first n images the turn stored, or a fixed refusal:
// a failed or cancelled turn, a failed image and a turn with no image all refuse.
func browserMCPImageDispatch(ctx context.Context, c *browserMCPImageCodex, adapter browserMCPImageAdapter, request browserMCPImageRequest) ([]browserMCPImageStaged, error) {
	collector := &browserMCPImageCollector{limit: request.n}
	decision := seam.ContinuationDecision{Mode: seam.ContinuationEmpty, Reason: "browser_mcp_generate_image", NativeHome: c.Home}
	control := &seam.ContinuationControl{Decision: decision,
		Authorize: func(context.Context, seam.RemoteContinuation) (seam.ContinuationDecision, *seam.TypedError) {
			return seam.ContinuationDecision{}, &seam.TypedError{Code: seam.CodeUnsafeRetry, Phase: seam.PhaseProvider,
				Retryability: seam.RetryNever, Fallback: seam.FallbackNever, Resumption: seam.ResumptionNone,
				Message: "generate_image continues no remote turn."}
		},
		BeforeTurn:  func(context.Context, seam.ContinuationDecision, seam.ProviderSession) error { return nil },
		ObserveTurn: func(context.Context, seam.ProviderSession) error { return nil },
	}
	operation := seam.NewOpaqueID()
	command := seam.SendCommand{CommandID: seam.NewOpaqueID(), ConversationID: seam.NewOpaqueID(), MessageID: seam.NewOpaqueID(),
		ModelBindingID: c.Binding.ModelBindingID, ExecutionMode: c.Binding.ExecutionMode, Input: seam.TextContent(browserMCPImageInstruction(request))}
	command.OperationID, command.TraceID = operation, seam.NewOpaqueID()
	req := seam.DispatchRequest{PermissionTier: seam.ResolvedPermissionTier{Tier: seam.PermissionTierPlan}, Command: command,
		Continuation: control, Binding: c.Binding, Credential: c.Credential, StreamID: seam.NewOpaqueID(), ModelMedia: collector}
	outcome, err := adapter.Dispatch(ctx, req, &browserMCPImageSink{})
	collector.mu.Lock()
	defer collector.mu.Unlock()
	switch {
	case ctx.Err() != nil:
		return nil, errors.New("generate_image: the call ended before Codex finished; no image was published.")
	case err != nil || outcome.Failure != nil:
		return nil, errors.New("generate_image: the Codex turn failed or was refused; no image was published.")
	case collector.failure != "":
		return nil, errors.New(browserMCPImageFailureText(collector.failure))
	case len(collector.kept) == 0:
		return nil, errors.New("generate_image: Codex finished without an image; no image was published.")
	}
	return append([]browserMCPImageStaged(nil), collector.kept...), nil
}

// browserMCPImageInstruction asks once, in text, for the count and the size: turn/start has no field that enforces either.
func browserMCPImageInstruction(request browserMCPImageRequest) string {
	size := "at a size of your choice"
	if request.size != "auto" {
		size = "at " + request.size + " pixels"
	}
	plural := "image"
	if request.n > 1 {
		plural = "images"
	}
	return fmt.Sprintf("Use your image generation tool to draw exactly %d %s %s. Run no command, edit no file and call no other tool. "+
		"The image request follows.\n\n%s", request.n, plural, size, request.prompt)
}

// browserMCPImageFailureText is the sentence for a failed image's code; a code outside this list, which may carry provider text, is never echoed.
func browserMCPImageFailureText(code string) string {
	switch code {
	case "usage_limit_exceeded":
		return "generate_image: Codex's image generation usage limit is reached; retry after it resets. No image was published."
	case "invalid_image_payload", "empty_image", "image_too_large", "not_an_image", "image_type_mismatch":
		return "generate_image: Codex returned image bytes Gormlin refuses (" + code + "); no image was published."
	case "codex_image_file_reference_unreadable":
		return "generate_image: Codex reported an image Gormlin cannot read; no image was published."
	case "no_image_returned":
		return "generate_image: Codex finished the image generation without an image; no image was published."
	}
	return "generate_image: Codex reported that image generation failed; no image was published."
}

// browserMCPImageCollector is the turn's seam.ModelMediaStore. It keeps the
// first limit images that are nonempty, within seam.MaxGeneratedImageBytes,
// sniffed as PNG, JPEG, GIF or WebP and of the declared type when one is
// declared; an image past the limit is dropped before it is kept.
type browserMCPImageCollector struct {
	limit int

	mu      sync.Mutex
	kept    []browserMCPImageStaged
	failure string // the first failed image's bounded code
}

func (s *browserMCPImageCollector) StoreGeneratedImage(_ context.Context, img seam.GeneratedImage) (seam.ContentBlock, error) {
	refuse := func(code string) (seam.ContentBlock, error) {
		return seam.ContentBlock{}, &seam.GeneratedMediaError{Code: code, Message: "generate_image refused the image (" + code + ")."}
	}
	if len(img.Data) == 0 {
		return refuse("empty_image")
	}
	if int64(len(img.Data)) > seam.MaxGeneratedImageBytes {
		return refuse("image_too_large")
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(img.Data))
	kind, known := browserMCPImageTypes[format]
	if err != nil || !known || config.Width <= 0 || config.Height <= 0 {
		return refuse("not_an_image")
	}
	if declared := strings.ToLower(strings.TrimSpace(img.MediaType)); declared != "" && declared != kind[0] {
		return refuse("image_type_mismatch")
	}
	media := img.Media
	block := seam.ContentBlock{Type: seam.ContentBlockImage, ProviderItemID: img.ProviderItemID, MediaType: kind[0],
		Size: int64(len(img.Data)), Generated: &media}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.kept) < s.limit {
		s.kept = append(s.kept, browserMCPImageStaged{data: img.Data, mime: kind[0], ext: kind[1]})
	}
	return block, nil
}

func (s *browserMCPImageCollector) FailedGeneratedImage(_ context.Context, itemID string, media seam.GeneratedMedia, code, _ string) seam.ContentBlock {
	if len(code) > 64 || strings.ContainsFunc(code, func(r rune) bool { return !(r == '_' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9') }) {
		code = "codex_image_failed"
	}
	s.mu.Lock()
	if s.failure == "" {
		s.failure = code
	}
	s.mu.Unlock()
	media.Failure = &seam.GeneratedMediaFailure{Code: code, Message: "The image was not generated."}
	return seam.ContentBlock{Type: seam.ContentBlockImage, ProviderItemID: itemID, Generated: &media}
}

// browserMCPImageSink keeps no event, so no delta or media reaches the wire, and ends a turn past browserMCPImageMaxEvents.
type browserMCPImageSink struct {
	mu     sync.Mutex
	events int
}

func (s *browserMCPImageSink) Emit(seam.StreamEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.events++; s.events > browserMCPImageMaxEvents {
		return errors.New("generate_image: the Codex turn emitted more events than one image call keeps")
	}
	return nil
}

// browserMCPImageDispatchLog is the adapter's logger: each record at warning
// or above reaches the server log as one fixed line with no message text and
// no field, because the adapter's records carry provider text and saved paths.
func browserMCPImageDispatchLog(log *slog.Logger) *slog.Logger {
	if log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return slog.New(browserMCPImageLogHandler{next: log.Handler()})
}

type browserMCPImageLogHandler struct{ next slog.Handler }

func (h browserMCPImageLogHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= slog.LevelWarn && h.next.Enabled(ctx, level)
}

func (h browserMCPImageLogHandler) Handle(ctx context.Context, record slog.Record) error {
	withheld := slog.NewRecord(record.Time, record.Level, "browser MCP image: a Codex dispatch record was withheld", 0)
	withheld.AddAttrs(slog.String("module", "browser-mcp"), slog.String("tool", browserMCPImageToolName))
	return h.next.Handle(ctx, withheld)
}

func (h browserMCPImageLogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h browserMCPImageLogHandler) WithGroup(string) slog.Handler      { return h }
