package capture

import (
	"encoding/hex"
	"fmt"
	"log/slog"
	"time"
)

const workerArg = "--internal-browser-capture-worker"
const maxRequestBytes = 4096
const maxPixels = 16 * 1024 * 1024
const maxPNGBytes = 32 * 1024 * 1024
const maxResponseBytes = 48 * 1024 * 1024

// Bounds use physical pixels; crop bounds are relative to the captured frame.
type Bounds struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}
type Geometry struct {
	ChildClientScreen Bounds `json:"child_client_screen"`
	FrameScreen       Bounds `json:"frame_screen"`
	Crop              Bounds `json:"crop"`
	FrameBoundsKind   string `json:"frame_bounds_kind"`
	DPI               uint32 `json:"dpi"`
}
type Metadata struct {
	Source                    string    `json:"source"`
	ShellHWND                 uint64    `json:"shell_hwnd"`
	ChildHWND                 uint64    `json:"child_hwnd"`
	OwnerPID                  uint32    `json:"owner_pid"`
	BrowserID                 int64     `json:"browser_id,omitempty"`
	RendererRequestID         int32     `json:"renderer_request_id,omitempty"`
	RendererViewHandle        uint64    `json:"renderer_view_handle,omitempty"`
	RendererTargetBounds      *Bounds   `json:"renderer_target_bounds,omitempty"`
	RendererTargetBoundsUnit  string    `json:"renderer_target_bounds_unit,omitempty"`
	MacWindowID               uint32    `json:"mac_window_id,omitempty"`
	MacViewHandle             uint64    `json:"mac_view_handle,omitempty"`
	BackingScale              float64   `json:"backing_scale,omitempty"`
	Before                    Geometry  `json:"before"`
	After                     Geometry  `json:"after"`
	NativeFrameTimestamp100ns int64     `json:"native_frame_timestamp_100ns"`
	NativeSessionStart100ns   int64     `json:"native_session_start_100ns"`
	TimestampBasis            string    `json:"timestamp_basis"`
	D3DDriver                 string    `json:"d3d_driver"`
	HardwareDeviceHRESULT     uint32    `json:"hardware_device_hresult"`
	StartedAt                 time.Time `json:"started_at"`
	CompletedAt               time.Time `json:"completed_at"`
	PixelFormat               string    `json:"pixel_format"`
	ColorLimitation           string    `json:"color_limitation"`
	HostAnnotationsIncluded   bool      `json:"host_annotations_included"`
	OSCursorExcluded          bool      `json:"os_cursor_excluded"`
	Consistency               string    `json:"consistency"`
}
type Result struct {
	PNG      []byte   `json:"png"`
	Width    int      `json:"width"`
	Height   int      `json:"height"`
	Metadata Metadata `json:"metadata"`
}
type Error struct {
	Code             string `json:"code"`
	Stage            string `json:"stage"`
	HRESULT          uint32 `json:"hresult"`
	ProcessError     string `json:"-"`
	WorkerStderrTail string `json:"-"`
}

func (e *Error) Error() string {
	if e.HRESULT == 0 {
		return fmt.Sprintf("browser capture: %s stage=%s", e.Code, e.Stage)
	}
	return fmt.Sprintf("browser capture: %s stage=%s hresult=0x%08x", e.Code, e.Stage, e.HRESULT)
}

type request struct {
	Version   int    `json:"version"`
	ChildHWND uint64 `json:"child_hwnd"`
	OwnerPID  uint32 `json:"owner_pid"`
	StageHWND uint64 `json:"stage_hwnd,omitempty"`
}
type response struct {
	Version int     `json:"version"`
	Result  *Result `json:"result,omitempty"`
	Error   *Error  `json:"error,omitempty"`
}

func logUndecodableResponse(raw []byte) {
	prefix := raw
	if len(prefix) > 32 {
		prefix = prefix[:32]
	}
	slog.Debug("browser capture worker response undecodable", "module", "browser", "stage", "decode_response",
		"response_bytes", len(raw), "response_prefix_hex", hex.EncodeToString(prefix))
}
