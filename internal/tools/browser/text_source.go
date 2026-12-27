package browser

import (
	"bytes"
	"context"
	"io"
	"os"
	"syscall"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/browser/dom"
)

type textSource interface {
	name() string
	read() (string, error)
}

type literalText string

func (literalText) name() string            { return "text" }
func (s literalText) read() (string, error) { return string(s), nil }

type fileText struct {
	file     *os.File
	port     FillDOM
	document FillDocument
}

func (fileText) name() string { return "text_file" }

func sourceError(message string) error {
	return newError("ERR-BROWSER-TEXT-SOURCE", "type_into_selector", message, nil)
}

func (f *Family) openTextSource(ctx context.Context, params map[string]any) (textSource, error) {
	text, textOK := params["text"].(string)
	path, pathOK := params["text_file"].(string)
	_, hasText := params["text"]
	_, hasPath := params["text_file"]
	if hasText && !textOK || hasPath && !pathOK || (text == "") == (path == "") {
		return nil, sourceError("provide exactly one non-empty string: text or text_file")
	}
	if text != "" {
		return literalText(text), nil
	}
	if f.TextFileRoot == nil {
		return nil, sourceError("no text root is configured; use text or configure a text root")
	}
	if len(path) > 1024 {
		return nil, sourceError("use a text_file path of at most 1024 bytes")
	}
	if optionalBool(params, "submit") {
		return nil, fillError("Submit by a separate action after filling the field.")
	}
	port, ok := f.DOM.(FillDOM)
	if !ok {
		return nil, fillError("Use a browser that supports document fill.")
	}
	document, err := port.Document(ctx)
	if err != nil || !document.Context.Valid() || document.Origin == "" {
		return nil, fillError(fillRefusals["stale_context"])
	}
	file, err := f.TextFileRoot.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, sourceError("use a readable relative text_file inside the text root")
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil, sourceError("use a regular file for text_file")
	}
	return fileText{file, port, document}, nil
}

func (s fileText) read() (string, error) {
	defer s.file.Close()
	data, err := io.ReadAll(io.LimitReader(s.file, dom.MaxFillBytes+1))
	if err != nil {
		return "", sourceError("use a readable text_file")
	}
	if len(data) > dom.MaxFillBytes {
		return "", sourceError("use a text_file of at most 131072 bytes")
	}
	if bytes.HasSuffix(data, []byte("\n")) {
		data = bytes.TrimSuffix(data[:len(data)-1], []byte("\r"))
	}
	if len(data) == 0 {
		return "", sourceError("provide non-empty text_file content")
	}
	if !utf8.Valid(data) {
		return "", sourceError("encode text_file as UTF-8")
	}
	return string(data), nil
}
