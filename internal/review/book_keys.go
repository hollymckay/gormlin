package review

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// The run comes from the page as well as from saved records. In particular
// never interpret a chat- prefix as authority to read an arbitrary path.
var runName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

func validRunName(run string) bool { return runName.MatchString(run) }

func (file runFile) checkRows(run string) error {
	if !validRunName(run) {
		return errors.New("review: invalid run id")
	}
	for _, row := range file.Proposals {
		if row == nil || string(row.Proposal.RunID) != run || row.Proposal.ID == "" {
			return fmt.Errorf("review: invalid proposal in %s", run)
		}
	}
	for _, a := range file.Actions {
		if a == nil || a.RunID != run {
			return fmt.Errorf("review: invalid action in %s", run)
		}
	}
	for _, c := range file.Captures {
		if c == nil || c.RunID != run {
			return fmt.Errorf("review: invalid capture in %s", run)
		}
	}
	return nil
}

// Some APIs carry only a proposal, receipt or replay key. Each name has its
// own small reverse lookup; no global directory or history is read on a miss.
// A key can occur in multiple runs (e.g. an inbox operation). Entries can
// outlive an undo, refused admission, archive or delete: they are hints only.
func keyPath(key string) string { return chatFolder + "/keys/" + digest([]byte(key)) + ".json" }

func (b *book) keyRuns(key string) ([]string, error) {
	if b.files == nil {
		return nil, nil
	}
	var runs []string
	if err := b.files.ReadJSON(keyPath(key), &runs); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("review: read lookup: %w", err)
	}
	if len(runs) == 0 {
		return nil, errors.New("review: invalid empty lookup")
	}
	return runs, nil
}

func (b *book) loadKey(key string) error {
	runs, err := b.keyRuns(key)
	if err != nil {
		return err
	}
	for _, run := range runs {
		if err := b.ensureRun(run); err != nil {
			return err
		}
	}
	return nil
}

func (b *book) loadCommand(c seam.ReviewCommand) error {
	if err := b.loadKey("command:" + string(c.CommandID)); err != nil {
		return err
	}
	return b.loadKey("proposal:" + string(c.ProposalID))
}

func callKey(operation, call string) string { return "call:" + operation + "\x00" + call }

func (b *book) indexKeys(run string, file runFile) error {
	var keys []string
	for _, row := range file.Proposals {
		keys = append(keys, "proposal:"+string(row.Proposal.ID))
		if row.OperationID != "" {
			keys = append(keys, callKey(row.OperationID, row.ToolCallID))
		}
	}
	for _, a := range file.Actions {
		keys = append(keys, "command:"+a.Command)
		if a.Action != "request_changes" {
			continue
		}
		keys = append(keys, "feedback:"+a.Task)
		var resource FeedbackResource
		if err := json.Unmarshal([]byte(a.Receipt), &resource); err != nil {
			return fmt.Errorf("review: feedback %s: %w", a.Task, err)
		}
		if resource.Delivery.WorkOriginID != "" {
			keys = append(keys, "item:"+string(resource.Delivery.WorkOriginID), "operation:"+string(resource.Delivery.OperationID))
		}
	}
	for _, c := range file.Captures {
		keys = append(keys, "capture:"+c.Command)
	}
	for _, key := range keys {
		runs, err := b.keyRuns(key)
		if err != nil {
			return err
		}
		if !slices.Contains(runs, run) {
			if err := b.files.WriteJSON(keyPath(key), append(runs, run)); err != nil {
				return fmt.Errorf("review: retain lookup: %w", err)
			}
		}
	}
	return nil
}
