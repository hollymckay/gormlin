package routing

import "time"

// DecisionSpec is one pinned build of the decision model and its decision
// bounds. Gormlin pins two, both by manifest digest: the 4B for Ollama
// running on a GPU (or Metal), the 0.8B where Ollama runs on the CPU only.
// Which one is active is decided from what Ollama itself declares about the
// processor (systemone/select.go), never from hardware Gormlin sniffs itself.
type DecisionSpec struct {
	// Model is the Ollama tag, Digest the manifest digest it must have
	// (Ollama /api/tags) and Bytes its download size (the Download action).
	Model  string
	Digest string
	Bytes  int64
	// Timeout bounds one decision (all its requests) when the model is loaded
	// and the processor evidence is known; LoadAllowance is added when Ollama
	// does not list it as loaded.
	Timeout       time.Duration
	LoadAllowance time.Duration
}

// The two pinned builds. Measured 2026-11-06, Ollama 0.40.4
// (OLLAMA_NUM_PARALLEL=1: the three requests run one after another), 120 mixed
// messages plus 60 states at the 1 KB bound, total decision time:
//
//	tev1:4b-q4_K_M, GPU (RTX 5070 Ti): p50 140 ms, p95 339 ms, p99 401 ms,
//	  max 413 ms; cold (unload, then one decision, disk cache warm) 3.9 and
//	  4.1 s. CPU-only (Ryzen 7 9800X3D; CUDA and Vulkan hidden): mixed p99
//	  6.9 s, 1 KB states p50 7.8 s, p99 12.7 s; cold 5.3 s.
//	tev1:0.8b-q8_0, CPU-only (same machine, CUDA and Vulkan hidden): all 180
//	  states p50 1.4 s, p95 4.4 s, p99 4.6 s, max 4.8 s (1 KB states p99
//	  4.8 s); cold 2.4 and 1.9 s.
//
// Cold decision re-measured 2026-12-13, Ollama 0.40.22 (16 parallel slots, the
// embedding model already resident, RTX 5070 Ti): with the old 10 s allowance
// (13 s in all) a cold decision failed all three requests at 12.99 s (the 4B's
// llama-server took 9.53 s to start); with a longer allowance the next cold
// decision answered in 26.8 s although llama-server started in 1.25 s - the
// first inference on a fresh server took ~25 s. A warm decision right after
// took 92 ms. Now that the router's keep_alive is an operator setting that
// unloads it when idle (default 30m), the cold path is the first message after
// every idle stretch, so the allowance is 40 s: about 1.5x that cold decision.
var (
	// DecisionGPU is the 4B, used when Ollama runs it entirely in GPU/Metal
	// memory. 3 s is about 7x its GPU p99; load allowance about 1.5x the cold
	// decision measured 2026-12-13.
	DecisionGPU = DecisionSpec{Model: DecisionModel,
		Digest: DecisionModelDigest, Bytes: DecisionModelBytes,
		Timeout: 3 * time.Second, LoadAllowance: 40 * time.Second}
	// DecisionCPU is the 0.8B, used when Ollama runs on the CPU only. 7 s is
	// about 1.5x its CPU p99 at the 1 KB bound.
	DecisionCPU = DecisionSpec{Model: "jeffrpierce/gormlin-router:0.8b-q8_0",
		Digest: "sha256:00324534504ca553d26a27ca96a846554454cabd0ee63b43fc655d434b4163fe", Bytes: 833606848,
		Timeout: 7 * time.Second, LoadAllowance: 40 * time.Second}
)

// DecisionProbeTimeout bounds the decision made while it is still unknown
// whether Ollama runs the 4B on a GPU: the 4B may then be loading onto a CPU,
// where its 1 KB p99 was 12.7 s (plus 18%). After that one decision the
// processor is known and the spec's own Timeout applies.
const DecisionProbeTimeout = 15 * time.Second

// Processor evidence values: what Ollama's /api/ps declared for a loaded
// decision model (size_vram against size), or unknown before any is loaded.
const (
	ProcessorUnknown = "unknown"
	ProcessorGPU     = "gpu"
	ProcessorCPU     = "cpu"
)

// DecisionSpecFor is the pinned spec whose tag is model, or false.
func DecisionSpecFor(model string) (DecisionSpec, bool) {
	for _, spec := range []DecisionSpec{DecisionGPU, DecisionCPU} {
		if spec.Model == model {
			return spec, true
		}
	}
	return DecisionSpec{}, false
}
