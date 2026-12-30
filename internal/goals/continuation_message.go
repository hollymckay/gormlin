package goals

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	continuationObjectiveBytes = 400
	continuationProgressBytes  = 480
	continuationStepBytes      = 160
	continuationStepsPerStatus = 3
)

// ContinuationMessage renders the saved decision's revision. A retry of the
// same wake command must carry identical input even if the goal has advanced.
func (s *Store) ContinuationMessage(decision seam.GoalContinuationDecision) (string, error) {
	g, err := s.loadForUpdate(decision.GoalID)
	if err != nil {
		return "", err
	}
	record, ok := g.specAt(decision.GoalRevision)
	if !ok {
		return "", fmt.Errorf("goals: continuation %s has no specification at revision %d", decision.DecisionID, decision.GoalRevision)
	}

	var message strings.Builder
	fmt.Fprintf(&message, "Goal objective: %s\nWhy this turn started: %s\n",
		continuationLine(record.Spec.Objective, continuationObjectiveBytes), continuationTrigger(g, decision))
	writeContinuationSteps(&message, "In progress", record.Spec.Steps, seam.GoalStepInProgress)
	writeContinuationSteps(&message, "Next pending steps", record.Spec.Steps, seam.GoalStepPending)
	var progress *seam.GoalProgress
	for i := len(g.body.Progress) - 1; i >= 0; i-- {
		entry := g.body.Progress[i]
		if entry.Revision > decision.GoalRevision {
			continue
		}
		progress = &entry.Progress
		break
	}
	if progress == nil {
		message.WriteString("Latest progress: none recorded.\n")
	} else {
		at := "time unavailable"
		if !progress.ReportedAt.IsZero() {
			at = progress.ReportedAt.UTC().Format(time.RFC3339)
		}
		fmt.Fprintf(&message, "Latest progress (%s): %s\n", at,
			continuationLine(progress.Summary, continuationProgressBytes))
	}
	message.WriteString("\nRead the current goal and check the state of its work before continuing.")
	return message.String(), nil
}

func writeContinuationSteps(message *strings.Builder, label string, steps []seam.GoalStep, status seam.GoalStepStatus) {
	fmt.Fprintln(message, label+":")
	count := 0
	for _, step := range steps {
		if step.Status != status {
			continue
		}
		count++
		if count <= continuationStepsPerStatus {
			fmt.Fprintf(message, "- %s\n", continuationLine(step.Text, continuationStepBytes))
		}
	}
	if count == 0 {
		fmt.Fprintln(message, "- None.")
	}
	if count > continuationStepsPerStatus {
		fmt.Fprintf(message, "- %d more omitted.\n", count-continuationStepsPerStatus)
	}
}

func continuationLine(text string, limit int) string {
	text = strings.Join(strings.Fields(strings.ToValidUTF8(text, "�")), " ")
	if len(text) <= limit {
		return text
	}
	const ellipsis = "…"
	end := limit - len(ellipsis)
	for !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + ellipsis
}

func continuationTrigger(g *goal, decision seam.GoalContinuationDecision) string {
	switch decision.Reason {
	case seam.GoalBoundaryReasonCheckIn:
		return "Goal check-in after being idle. Check the actual state of the work and act on anything finished or stuck."
	case seam.GoalBoundaryReasonProviderRetry:
		return "The wait before retrying the model provider ended."
	case seam.GoalBoundaryReasonHostRestart:
		return seam.GoalHostRestartInput
	case seam.GoalBoundaryReasonCrashRestart:
		return seam.GoalCrashRestartInput
	}
	if decision.BoundaryCommandID == "" {
		return "The previous goal turn ended."
	}
	for i := len(g.body.Receipts) - 1; i >= 0; i-- {
		receipt := g.body.Receipts[i]
		if receipt.Revision > decision.GoalRevision || receipt.CommandID != decision.BoundaryCommandID {
			continue
		}
		switch {
		case receipt.Action == seam.GoalResume:
			return "The goal was resumed."
		case receipt.SourceHumanMessage != "":
			return "An operator message prompted a goal command."
		case receipt.Action == seam.GoalCreate:
			return "The goal was created."
		case receipt.Action == seam.GoalMove:
			return "The goal was moved to this conversation."
		default:
			return "A goal command requested another turn."
		}
	}
	if childJobBoundary(g, decision) {
		return "A background job linked to this goal finished."
	}
	return "The host scheduled another goal turn."
}
