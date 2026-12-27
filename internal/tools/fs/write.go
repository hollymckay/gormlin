package fs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	it "github.com/jeffpierce/gormlin/internal/tools"
)

const maxWriteHashBytes = 5 * 1024 * 1024

func optionalText(params map[string]interface{}, name string) (string, bool, error) {
	raw, supplied := params[name]
	if !supplied {
		return "", false, nil
	}
	value, ok := raw.(string)
	if !ok {
		return "", true, fmt.Errorf("the %q parameter must be a string", name)
	}
	return value, true, nil
}

// Write is ported from the earlier implementation's hash/append/write/read-back path.
// The clean-room path resolves relative names against its workspace context,
// checks policy before creating parents, names missing-file hash assertions,
// and omits the post-write hash when a bounded 5 MB read-back is not possible.
func Write(ctx context.Context, params map[string]interface{}) (it.ToolResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	rawPath, err := requireString(params, "path")
	if err != nil {
		return it.ToolResult{}, err
	}
	path, err := resolvePath(ctx, rawPath)
	if err != nil {
		return it.ToolResult{}, err
	}
	content := ""
	if raw, ok := params["content"]; ok {
		var valid bool
		content, valid = raw.(string)
		if !valid {
			return it.ToolResult{}, fmt.Errorf("the %q parameter must be a string", "content")
		}
	}
	appendMode, err := optionalBool(params, "append", false)
	if err != nil {
		return it.ToolResult{}, err
	}
	overwrite, err := optionalBool(params, "overwrite", true)
	if err != nil {
		return it.ToolResult{}, err
	}
	_, overwriteSupplied := params["overwrite"]
	expectedHash, hashSupplied, err := optionalText(params, "hash")
	if err != nil {
		return it.ToolResult{}, err
	}
	if appendMode && hashSupplied {
		return it.ToolResult{}, newToolError(CodePath, "append and hash may not be used together; a hash guards replacement, not an append", nil)
	}
	if appendMode && overwriteSupplied {
		return it.ToolResult{}, newToolError(CodePath, "append and overwrite may not be used together; omit overwrite when appending", nil)
	}
	if !overwrite && hashSupplied {
		return it.ToolResult{}, newToolError(CodePath, "hash and overwrite:false may not be used together; a hash guards replacement of existing content", nil)
	}

	slog.Default().DebugContext(ctx, "fs write starting", "module", fsModule, "action", "write", "path", path, "append", appendMode, "overwrite", overwrite)
	// The fs family dispatcher consults Policy.Decide before it invokes any
	// action. Keep this function side-effect free until that caller has returned
	// an allow decision; the first mutation below is MkdirAll.

	if overwrite || appendMode {
		path, err = writeTarget(ctx, "write", path)
		if err != nil {
			return it.ToolResult{}, mutationError("could not resolve write target", err)
		}
	}
	// At the Project tier the folder is opened and checked here, once; missing
	// ones are made below, after the hash guard, in the one that was checked.
	folder, name, err := openFolder(ctx, "write", path)
	defer func() { folder.close() }()
	var before *fileSnapshot
	if err == nil && overwrite && !appendMode {
		before, err = snapshotFile(folder, name)
	}
	if err != nil && !os.IsNotExist(err) {
		return it.ToolResult{}, mutationError("could not inspect replacement target", err)
	}
	// A supplied hash guards overwrite mode only. Reading before MkdirAll keeps
	// a failed assertion against a missing file side-effect free.
	if hashSupplied && !appendMode {
		var existing []byte
		var readErr error
		if before == nil {
			readErr = os.ErrNotExist
		} else {
			existing = before.data
		}
		if readErr != nil {
			if os.IsNotExist(readErr) {
				slog.Default().InfoContext(ctx, "fs write hash mismatch on missing file", "module", fsModule, "action", "write", "path", path, "expected_hash", expectedHash, "actual_hash", "<missing>", "receipt", true)
				message := fmt.Sprintf("a hash was supplied for %q, but the file does not exist (expected hash %s, actual hash <missing>); no prior content can match", rawPath, expectedHash)
				return it.ToolResult{}, newToolError(CodeHashMismatch, message, readErr)
			}
			slog.Default().ErrorContext(ctx, "fs write hash guard read failed", "module", fsModule, "action", "write", "path", path, "expected_hash", expectedHash, "error", readErr, "receipt", true)
			return it.ToolResult{}, newToolError(CodePath, fmt.Sprintf("the file %q could not be read to verify the supplied hash", rawPath), readErr)
		}
		actualHash := sha256Hex(existing)
		if !strings.EqualFold(actualHash, expectedHash) {
			message := fmt.Sprintf("the file %q changed before fs.write (expected hash %s); re-read before overwriting", path, expectedHash)
			slog.Default().InfoContext(ctx, "fs write hash mismatch", "module", fsModule, "action", "write", "path", path, "expected_hash", expectedHash, "actual_hash", actualHash, "receipt", true)
			return it.ToolResult{}, newToolError(CodeHashMismatch, message, fmt.Errorf("expected hash %s", expectedHash))
		}
		slog.Default().InfoContext(ctx, "fs write hash guard passed", "module", fsModule, "action", "write", "path", path, "hash", actualHash, "receipt", true)
	}

	mutationStep("checked")
	if err = folder.make(); readDenied(err) {
		return it.ToolResult{}, err // logged where it was decided
	}
	if err != nil {
		slog.Default().ErrorContext(ctx, "fs write parent directory creation failed", "module", fsModule, "action", "write", "path", path, "error", err, "receipt", true)
		return it.ToolResult{}, newToolError(CodePath, fmt.Sprintf("the directory for %q could not be created", rawPath), err)
	}
	var written os.FileInfo
	if appendMode {
		// An append must not land on an inode a concurrent in-process
		// replacement is about to rename away, so it holds the gate.
		unlock, err := beginMutation(ctx, "append")
		if err != nil {
			return it.ToolResult{}, err
		}
		defer unlock()
		file, created, openErr := openAppend(folder, name)
		if openErr != nil {
			if readDenied(openErr) {
				return it.ToolResult{}, openErr // logged where it was decided
			}
			slog.Default().ErrorContext(ctx, "fs write append open failed", "module", fsModule, "action", "write", "path", path, "error", openErr, "receipt", true)
			return it.ToolResult{}, newToolError(CodePath, fmt.Sprintf("the file %q could not be opened for appending", rawPath), openErr)
		}
		_, writeErr := file.WriteString(content)
		written, _ = file.Stat() // without it no file is taken for the one written
		closeErr := file.Close()
		if writeErr != nil {
			slog.Default().ErrorContext(ctx, "fs write append failed", "module", fsModule, "action", "write", "path", path, "error", writeErr, "receipt", true)
			return it.ToolResult{}, newToolError(CodePath, fmt.Sprintf("the content could not be appended to %q", rawPath), writeErr)
		}
		if closeErr != nil {
			slog.Default().ErrorContext(ctx, "fs write append close failed", "module", fsModule, "action", "write", "path", path, "error", closeErr, "receipt", true)
			return it.ToolResult{}, newToolError(CodePath, fmt.Sprintf("the appended file %q could not be closed", rawPath), closeErr)
		}
		// A new name is a directory change; an append to an existing file is not.
		if created {
			if flushErr := folder.sync(name); flushErr != nil {
				slog.Default().ErrorContext(ctx, "fs write append directory flush failed", "module", fsModule, "action", "write", "path", path, "cause", "append_create_dir_flush_failed", "error", flushErr, "receipt", true)
				failure := newToolError(CodePath, fmt.Sprintf("the content was appended and %q was created, but its directory could not be flushed to disk; the new name may not survive a power loss", rawPath), flushErr)
				return it.ToolResult{}, it.WithUncertainEffect(failure)
			}
			slog.Default().InfoContext(ctx, "fs write append created", "module", fsModule, "action", "write", "path", path, "dir_flushed", true, "receipt", true)
		}
	} else {
		// A missing target is published with no-replace even when overwrite was
		// requested: a new external creator must not be mistaken for our snapshot.
		if written, err = stagedWrite(ctx, folder, name, []byte(content), overwrite && before != nil, before); err != nil {
			if !ruledOut(err) {
				slog.Default().ErrorContext(ctx, "fs write publication failed", "module", fsModule, "action", "write", "path", path, "error", err, "receipt", true)
			}
			if !overwrite && os.IsExist(err) {
				return it.ToolResult{}, newToolError(CodePath, fmt.Sprintf("the file %q already exists; overwrite:false refused to replace it", rawPath), err)
			}
			return it.ToolResult{}, mutationError(fmt.Sprintf("the file %q could not be written", rawPath), err)
		}
	}

	mutationStep("published")
	result := map[string]interface{}{"path": rawPath, "written": true, "append": appendMode}
	info, statErr := folder.published(name, written)
	if statErr != nil {
		result["hash_omitted"] = true
		slog.Default().WarnContext(ctx, "fs write completed without hash", "module", fsModule, "action", "write", "path", path, "hash_omitted", true, "reason", "stat_failed", "error", statErr, "receipt", true)
		return jsonResult(result)
	}
	result["size"] = info.Size()
	if info.Size() > maxWriteHashBytes {
		result["hash_omitted"] = true
		slog.Default().InfoContext(ctx, "fs write completed without hash", "module", fsModule, "action", "write", "path", path, "size", info.Size(), "hash_omitted", true, "reason", "too_large", "receipt", true)
		return jsonResult(result)
	}

	finalHash, omitted, readErr := readBackHash(folder, name, written)
	if readErr != nil || omitted {
		result["hash_omitted"] = true
		slog.Default().WarnContext(ctx, "fs write completed without hash", "module", fsModule, "action", "write", "path", path, "size", info.Size(), "hash_omitted", true, "reason", readBackReason(readErr, omitted), "receipt", true)
		return jsonResult(result)
	}
	result["hash"] = finalHash
	slog.Default().InfoContext(ctx, "fs write completed", "module", fsModule, "action", "write", "path", path, "size", info.Size(), "append", appendMode, "receipt", true)
	return jsonResult(result)
}

// openAppend reports whether this call created the file. Only a create changes
// the directory, so only a create needs its directory flushed; an append to an
// existing name must not report a create just because O_CREATE was accepted.
// At the Project tier it is opened in the checked folder, and a credential
// file reached by another name is refused before anything is written.
func openAppend(folder *mutationFolder, name string) (*os.File, bool, error) {
	path := folder.entry(name)
	if folder.held() {
		file, created, verdict, err := folder.dir.OpenAppend(name, path)
		if file == nil && err == nil {
			err = folder.refuse(verdict)
		}
		return file, created, err
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err == nil {
		return file, true, nil
	}
	if !errors.Is(err, os.ErrExist) {
		return nil, false, err
	}
	file, err = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0644)
	return file, false, err
}

// readBackHash hashes the published file: at the Project tier only when what
// it opened is the file this call wrote.
func readBackHash(folder *mutationFolder, name string, written os.FileInfo) (string, bool, error) {
	file, err := folder.open(name)
	if err != nil {
		return "", true, err
	}
	defer file.Close()
	if folder.held() {
		if info, err := file.Stat(); err != nil || !os.SameFile(info, written) {
			return "", true, errors.Join(errPublishedReplaced, err)
		}
	}
	data, err := io.ReadAll(io.LimitReader(file, maxWriteHashBytes+1))
	if err != nil {
		return "", true, err
	}
	if len(data) > maxWriteHashBytes {
		return "", true, nil
	}
	return sha256Hex(data), false, nil
}
func readBackReason(err error, omitted bool) string {
	if err != nil {
		return "read_back_failed"
	}
	return "too_large_or_grew"
}
