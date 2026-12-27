package fs

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	it "github.com/jeffpierce/gormlin/internal/tools"
)

// CodeHashMismatch is returned when a write or edit assertion is stale.
const CodeHashMismatch = "ERR-TOOL-HASH-MISMATCH"

type editOp struct{ search, replace string }

// Edit applies exact text replacements to one file snapshot. A caller can
// supply a hash to require that the snapshot matches a prior read or write.
func Edit(ctx context.Context, params map[string]interface{}) (it.ToolResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	rawPath, err := requireString(params, "path")
	if err != nil {
		return it.ToolResult{}, err
	}
	var expectedHash string
	if _, supplied := params["hash"]; supplied {
		expectedHash, err = requireString(params, "hash")
		if err != nil {
			return it.ToolResult{}, err
		}
	}
	path, err := resolvePath(ctx, rawPath)
	if err != nil {
		return it.ToolResult{}, err
	}
	slog.Default().DebugContext(ctx, "fs edit starting", "module", fsModule, "action", "edit", "path", path)
	// Policy.Decide is consulted by the fs family dispatcher before this action
	// is called; no mutation occurs until after the guard and edit validation.

	edits, err := parseEdits(params)
	if err != nil {
		slog.Default().InfoContext(ctx, "fs edit rejected invalid edits", "module", fsModule, "action", "edit", "path", path, "error", err, "receipt", true)
		return it.ToolResult{}, err
	}
	path, err = writeTarget(ctx, "edit", path)
	if readDenied(err) {
		return it.ToolResult{}, err // logged where it was decided
	}
	if err != nil {
		return it.ToolResult{}, newToolError(CodePath, "could not resolve edit target", err)
	}
	folder, name, err := openFolder(ctx, "edit", path)
	defer folder.close()
	var before *fileSnapshot
	if err == nil {
		before, err = snapshotFile(folder, name)
	}
	if err != nil {
		if !ruledOut(err) {
			slog.Default().InfoContext(ctx, "fs edit read failed", "module", fsModule, "action", "edit", "path", path, "error", err, "receipt", true)
		}
		return it.ToolResult{}, mutationError(fmt.Sprintf("the file %q could not be read", rawPath), err)
	}
	mutationStep("checked")
	data := before.data
	if expectedHash != "" {
		actualHash := sha256Hex(data)
		if !strings.EqualFold(actualHash, expectedHash) {
			message := fmt.Sprintf("the file %q changed before fs.edit (expected hash %s); re-read before editing", rawPath, expectedHash)
			slog.Default().InfoContext(ctx, "fs edit hash mismatch", "module", fsModule, "action", "edit", "path", path, "expected_hash", expectedHash, "actual_hash", actualHash, "receipt", true)
			return it.ToolResult{}, newToolError(CodeHashMismatch, message, fmt.Errorf("expected hash %s", expectedHash))
		}
		slog.Default().InfoContext(ctx, "fs edit hash guard passed", "module", fsModule, "action", "edit", "path", path, "hash", actualHash, "receipt", true)
	}

	content, encoding, err := editableText(data)
	if err != nil {
		return it.ToolResult{}, newToolError(CodeBinary, err.Error(), err)
	}
	hasCRLF := strings.Contains(content, "\r\n")
	content = normalizeCRLF(content)
	applied := 0
	for index, edit := range edits {
		if edit.search == edit.replace {
			continue
		}
		matches := strings.Count(content, edit.search)
		if matches == 0 {
			slog.Default().InfoContext(ctx, "fs edit search string not found", "module", fsModule, "action", "edit", "path", path, "edit_index", index+1, "matches", matches, "receipt", true)
			return it.ToolResult{}, fmt.Errorf("edit %d: the search string was not found in the file: %s", index+1, preview(edit.search))
		}
		if matches != 1 {
			slog.Default().InfoContext(ctx, "fs edit search string matched more than once", "module", fsModule, "action", "edit", "path", path, "edit_index", index+1, "matches", matches, "receipt", true)
			return it.ToolResult{}, fmt.Errorf("edit %d: the search string must match exactly once (matched %d times)", index+1, matches)
		}
		content = strings.Replace(content, edit.search, edit.replace, 1)
		applied++
	}
	if hasCRLF {
		content = strings.ReplaceAll(content, "\n", "\r\n")
	}
	encoded := data
	if applied > 0 {
		encoded = encodeEditedText(content, encoding)
	}
	if _, err := stagedWrite(ctx, folder, name, encoded, true, before); err != nil {
		if !ruledOut(err) {
			slog.Default().ErrorContext(ctx, "fs edit write failed", "module", fsModule, "action", "edit", "path", path, "error", err, "receipt", true)
		}
		return it.ToolResult{}, mutationError(fmt.Sprintf("the edited content could not be written to %q", rawPath), err)
	}
	finalHash := sha256Hex(encoded)
	totalLines := countLines(content)
	slog.Default().InfoContext(ctx, "fs edit completed", "module", fsModule, "action", "edit", "path", path, "edits_applied", applied, "total_lines", totalLines, "receipt", true)
	return jsonResult(map[string]interface{}{
		"path": rawPath, "hash": finalHash, "edits_applied": applied, "total_lines": totalLines,
	})
}

// parseEdits mirrors the earlier edit validator. CRLF is flattened before the exactly-one-match
// loop and before a replacement can be restored to disk.
func parseEdits(params map[string]interface{}) ([]editOp, error) {
	raw, ok := params["edits"]
	if !ok {
		return nil, fmt.Errorf("the \"edits\" parameter is required")
	}
	var items []interface{}
	switch value := raw.(type) {
	case []interface{}:
		items = value
	case []map[string]interface{}:
		items = make([]interface{}, len(value))
		for i := range value {
			items[i] = value[i]
		}
	default:
		return nil, fmt.Errorf("the \"edits\" parameter must be an array")
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("the \"edits\" array must contain at least one search/replace operation")
	}
	result := make([]editOp, 0, len(items))
	for index, item := range items {
		fields, ok := item.(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("edit %d: expected an object with \"search\" and \"replace\" fields", index+1)
		}
		search, ok := fields["search"].(string)
		if !ok {
			return nil, fmt.Errorf("edit %d: \"search\" must be a non-empty string", index+1)
		}
		replace, ok := fields["replace"].(string)
		if !ok && fields["replace"] != nil {
			return nil, fmt.Errorf("edit %d: \"replace\" must be a string", index+1)
		}
		search = normalizeCRLF(search)
		replace = normalizeCRLF(replace)
		if search == "" {
			return nil, fmt.Errorf("edit %d: \"search\" must be a non-empty string", index+1)
		}
		result = append(result, editOp{search: search, replace: replace})
	}
	return result, nil
}

func preview(value string) string {
	if len(value) > 80 {
		return value[:80] + "..."
	}
	return value
}
