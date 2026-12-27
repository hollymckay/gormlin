package main

// browser_mcp_image.go -- the --browser-mcp server's generate_image tool: its
// schema, its argument checks and the order of its steps. Authority is fixed
// by composition (browserMCPWorker.image) and never read from a call's
// arguments; the image bytes go to the artifact store, never to the wire.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	browserMCPImageToolName = "generate_image"
	// browserMCPImageAllowWord is the word a caller's profile must carry; browserMCPIdentity carries none.
	browserMCPImageAllowWord = "generate_image"
	// browserMCPImageMaxCount bounds n; browserMCPImageDailyLimit bounds reservations per UTC day across every agent sharing the artifact root.
	browserMCPImageMaxCount   = 4
	browserMCPImageDailyLimit = 40
	// browserMCPImageMaxPrompt is seam.MaxGeneratedPromptBytes, the provenance bound of a generated image's prompt.
	browserMCPImageMaxPrompt = seam.MaxGeneratedPromptBytes
	// browserMCPImageMaxSession bounds the trusted caller session written into each share row.
	browserMCPImageMaxSession = 256
	browserMCPImageUncharged  = " Nothing was charged against the daily image limit."
	browserMCPImageCharged    = " The reservation is not refunded."
)

const browserMCPArtifactsEnv = "GORMLIN_IMAGE_ARTIFACTS_DIR"

// errBrowserMCPImageReserveUnsynced is a reservation renamed into place whose directory sync failed: a reader may already count it, so the caller never says nothing was charged.
var errBrowserMCPImageReserveUnsynced = errors.New("generate_image: the daily image count was written but its directory could not be synced, so the reservation may stand; no image was generated.")

// browserMCPImageArtifacts reserves and publishes under the artifact lock;
// browser_mcp_image_quota.go sets it where flock exists (unix), and elsewhere
// generate_image refuses before any reservation.
var browserMCPImageArtifacts interface {
	reserve(dir string, n int, now time.Time) error
	publish(dir, session string, images []browserMCPImageStaged, now time.Time) ([]browserMCPImageResult, error)
}

// browserMCPImageSizes are the sizes a call may ask for; auto lets Codex choose.
var browserMCPImageSizes = []string{"auto", "1024x1024", "1536x1024", "1024x1536"}

var browserMCPImageSchema = json.RawMessage(`{"type":"object","properties":{` +
	`"prompt":{"type":"string","minLength":1,"maxLength":4000,"description":"What to draw."},` +
	`"n":{"type":"integer","minimum":1,"maximum":4,"default":1,"description":"How many images, 1 to 4."},` +
	`"size":{"type":"string","enum":["auto","1024x1024","1536x1024","1024x1536"],"default":"auto"}},` +
	`"required":["prompt"],"additionalProperties":false}`)

func browserMCPImageTool() browserMCPTool {
	return browserMCPTool{Name: browserMCPImageToolName, InputSchema: browserMCPImageSchema,
		Description: "Generate up to 4 images through Codex under its ChatGPT sign-in and save each to the artifact store of " +
			"the caller's session. Returns one {id,size,mime,cost} object per image, never the bytes. At most 40 images a UTC day across all agents."}
}

// browserMCPImageWiring is the trusted composition of one caller: its caller
// session, its profile and that profile's allow words, and the managed Codex
// route. Only a composition sets it; a nil wiring refuses every call.
type browserMCPImageWiring struct {
	Session string
	Profile string
	Allow   []string
	Codex   *browserMCPImageCodex
	// Now is the clock of the daily limit and of row stamps; nil is time.Now.
	Now func() time.Time
}

// browserMCPImage is a server's generate_image: the wiring and the server's log, which never receives provider text or paths.
type browserMCPImage struct {
	wiring *browserMCPImageWiring
	log    *slog.Logger
}

// browserMCPImageRequest is one call's checked arguments.
type browserMCPImageRequest struct {
	prompt string
	n      int
	size   string
}

// browserMCPImageResult is the one text object returned per published image.
type browserMCPImageResult struct {
	ID   string  `json:"id"`
	Size int64   `json:"size"`
	MIME string  `json:"mime"`
	Cost *string `json:"cost"`
}

// generateImage refuses an unauthorized caller, bad arguments and an
// unconfigured route before the reservation; reserves n under the artifact
// lock and releases it; drives one Codex turn; then publishes the first
// min(n, received) images under the lock again. A reservation is never
// refunded, so a crash or a failure after it costs its n.
func (s *browserMCPServer) generateImage(ctx context.Context, arguments json.RawMessage) browserMCPCallResult {
	if s.image == nil || s.image.wiring == nil {
		return browserMCPText("generate_image: this caller is not enabled: it needs a trusted caller session and the generate_image allow word for its profile."+browserMCPImageUncharged, true)
	}
	image, wiring := s.image, s.image.wiring
	if err := browserMCPImageAuthorized(wiring); err != nil {
		image.receipt("refused", "unauthorized", 0)
		return browserMCPText(err.Error()+browserMCPImageUncharged, true)
	}
	request, err := browserMCPImageParse(arguments)
	if err != nil {
		image.receipt("refused", "invalid_arguments", 0)
		return browserMCPText(err.Error()+browserMCPImageUncharged, true)
	}
	adapter, err := browserMCPImageCodexReady(wiring.Codex, image.log)
	if err != nil {
		image.receipt("refused", "codex_unconfigured", 0)
		return browserMCPText(err.Error()+browserMCPImageUncharged, true)
	}
	store := browserMCPImageArtifacts
	if store == nil {
		image.receipt("refused", "no_artifact_lock", 0)
		return browserMCPText("generate_image: this platform has no artifact store lock."+browserMCPImageUncharged, true)
	}
	root := os.Getenv(browserMCPArtifactsEnv)
	if !filepath.IsAbs(root) {
		image.receipt("refused", "no_artifact_dir", 0)
		return browserMCPText("generate_image: GORMLIN_IMAGE_ARTIFACTS_DIR is not set to an absolute directory."+browserMCPImageUncharged, true)
	}
	if err := store.reserve(root, request.n, wiring.now()); err != nil {
		if errors.Is(err, errBrowserMCPImageReserveUnsynced) {
			image.receipt("failed", "reservation_unsynced", request.n)
			return browserMCPText(err.Error()+browserMCPImageCharged, true)
		}
		image.receipt("refused", "reservation", request.n)
		return browserMCPText(err.Error()+browserMCPImageUncharged, true)
	}
	image.receipt("reserved", "", request.n)
	images, err := browserMCPImageDispatch(ctx, wiring.Codex, adapter, request)
	if err != nil {
		image.receipt("failed", "dispatch", request.n)
		return browserMCPText(err.Error()+browserMCPImageCharged, true)
	}
	results, err := store.publish(root, wiring.Session, images, wiring.now())
	if err != nil {
		image.receipt("failed", "publication", request.n)
		return browserMCPText(err.Error()+browserMCPImageCharged, true)
	}
	content := make([]browserMCPContent, 0, len(results))
	for _, result := range results {
		encoded, err := json.Marshal(result)
		if err != nil {
			return browserMCPText("generate_image: the result could not be encoded."+browserMCPImageCharged, true)
		}
		content = append(content, browserMCPContent{Type: "text", Text: string(encoded)})
	}
	image.receipt("published", "", len(results))
	return browserMCPCallResult{Content: content}
}

func (w *browserMCPImageWiring) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

// receipt logs one decision by its fixed outcome and cause words and a count; never a prompt, a path or provider text.
func (i *browserMCPImage) receipt(outcome, cause string, count int) {
	if i.log == nil {
		return
	}
	i.log.Info("browser MCP image receipt", "module", "browser-mcp", "receipt", true, "tool", browserMCPImageToolName,
		"outcome", outcome, "cause", cause, "count", count)
}

// browserMCPImageAuthorized needs a nonblank bounded caller session and a
// profile whose allow words name generate_image; the fixed browser-MCP identity is neither.
func browserMCPImageAuthorized(w *browserMCPImageWiring) error {
	session := w.Session
	if strings.TrimSpace(session) == "" || session != strings.TrimSpace(session) || len(session) > browserMCPImageMaxSession ||
		!utf8.ValidString(session) || strings.ContainsFunc(session, func(r rune) bool { return r < 0x20 || r == 0x7f }) ||
		session == browserMCPIdentity {
		return errors.New("generate_image: this caller has no trusted caller session.")
	}
	if strings.TrimSpace(w.Profile) == "" || w.Profile == browserMCPIdentity {
		return errors.New("generate_image: this caller has no profile that grants generate_image.")
	}
	for _, word := range w.Allow {
		if word == browserMCPImageAllowWord {
			return nil
		}
	}
	return fmt.Errorf("generate_image: the profile of this caller does not carry the %s allow word.", browserMCPImageAllowWord)
}

// browserMCPImageParse admits exactly the keys prompt, n and size, each once:
// a nonblank prompt of at most browserMCPImageMaxPrompt bytes, n as an integer
// literal 1 to 4 (default 1) and a listed size (default auto). Any other key,
// an identity or a path included, is refused.
func browserMCPImageParse(arguments json.RawMessage) (browserMCPImageRequest, error) {
	fields, ok := browserMCPJSONFields(arguments, "prompt", "n", "size")
	if !ok {
		return browserMCPImageRequest{}, errors.New("generate_image: arguments must be one JSON object with prompt, and optionally n and size, and no other key.")
	}
	request := browserMCPImageRequest{n: 1, size: "auto"}
	raw, ok := fields["prompt"]
	if !ok || len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &request.prompt) != nil {
		return browserMCPImageRequest{}, errors.New("generate_image: prompt is required as a string.")
	}
	if strings.TrimSpace(request.prompt) == "" || len(request.prompt) > browserMCPImageMaxPrompt ||
		!utf8.ValidString(request.prompt) || strings.ContainsRune(request.prompt, 0) {
		return browserMCPImageRequest{}, fmt.Errorf("generate_image: prompt must be nonblank text of at most %d bytes.", browserMCPImageMaxPrompt)
	}
	if raw, ok := fields["n"]; ok {
		if len(raw) != 1 || raw[0] < '1' || raw[0] > '0'+browserMCPImageMaxCount {
			return browserMCPImageRequest{}, fmt.Errorf("generate_image: n must be an integer from 1 to %d.", browserMCPImageMaxCount)
		}
		request.n = int(raw[0] - '0')
	}
	if raw, ok := fields["size"]; ok {
		var size string
		if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &size) != nil || !browserMCPImageSize(size) {
			return browserMCPImageRequest{}, fmt.Errorf("generate_image: size must be one of %s.", strings.Join(browserMCPImageSizes, ", "))
		}
		request.size = size
	}
	return request, nil
}

// browserMCPJSONFields reads one JSON object whose every key is one of
// allowed, spelled exactly and given once, followed by nothing but
// whitespace; any other input, a trailing token or a case-folded key included, is false.
func browserMCPJSONFields(data []byte, allowed ...string) (map[string]json.RawMessage, bool) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, false
	}
	fields := map[string]json.RawMessage{}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return nil, false
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, false
		}
		if _, seen := fields[key]; seen || !slices.Contains(allowed, key) {
			return nil, false
		}
		fields[key] = value
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return nil, false
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, false
	}
	return fields, true
}

func browserMCPImageSize(size string) bool {
	for _, known := range browserMCPImageSizes {
		if size == known {
			return true
		}
	}
	return false
}
