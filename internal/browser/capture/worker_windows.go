//go:build windows && cgo

package capture

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
)

// WorkerMain handles only the exact private worker argv. The caller must exit
// immediately when handled, before starting CEF, shell or provider work.
func WorkerMain(args []string, stdin io.Reader, stdout, stderr io.Writer) (handled bool, exitCode int) {
	if len(args) == 0 || args[0] != workerArg {
		return false, 0
	}
	if len(args) != 1 {
		return true, 2
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, maxRequestBytes+1))
	if err != nil || len(raw) > maxRequestBytes {
		return writeResponse(stdout, response{Version: 1, Error: &Error{Code: "worker_protocol", Stage: "request_size"}})
	}
	req, err := decodeRequest(raw)
	if err != nil || req.Version != 1 || req.ChildHWND == 0 || req.OwnerPID == 0 || req.OwnerPID == uint32(os.Getpid()) {
		return writeResponse(stdout, response{Version: 1, Error: &Error{Code: "worker_protocol", Stage: "request_identity"}})
	}
	result, captureErr := onCaptureThread(func() (Result, *Error) { return captureNative(req) })
	if captureErr != nil {
		return writeResponse(stdout, response{Version: 1, Error: captureErr})
	}
	return writeResponse(stdout, response{Version: 1, Result: &result})
}

func decodeRequest(raw []byte) (request, error) {
	var req request
	dec := json.NewDecoder(bytes.NewReader(raw))
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return req, fmt.Errorf("request is not an object")
	}
	seen := map[string]bool{}
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok || seen[name] {
			return req, fmt.Errorf("invalid or duplicate request field")
		}
		seen[name] = true
		switch name {
		case "version":
			err = dec.Decode(&req.Version)
		case "child_hwnd":
			err = dec.Decode(&req.ChildHWND)
		case "owner_pid":
			err = dec.Decode(&req.OwnerPID)
		case "stage_hwnd":
			err = dec.Decode(&req.StageHWND)
		default:
			return req, fmt.Errorf("unknown request field")
		}
		if err != nil {
			return req, err
		}
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim('}') || !seen["version"] || !seen["child_hwnd"] || !seen["owner_pid"] {
		return req, fmt.Errorf("incomplete request")
	}
	var extra any
	if dec.Decode(&extra) != io.EOF {
		return req, fmt.Errorf("trailing request data")
	}
	return req, nil
}
func writeResponse(out io.Writer, r response) (bool, int) {
	writer := &limitWriter{writer: out, remaining: maxResponseBytes}
	if err := json.NewEncoder(writer).Encode(r); err != nil {
		return true, 3
	}
	if r.Error != nil {
		return true, 1
	}
	return true, 0
}

type limitWriter struct {
	writer    io.Writer
	remaining int
}

func (w *limitWriter) Write(p []byte) (int, error) {
	if len(p) > w.remaining {
		return 0, io.ErrShortWrite
	}
	n, err := w.writer.Write(p)
	w.remaining -= n
	return n, err
}
