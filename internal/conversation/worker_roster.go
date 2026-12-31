package conversation

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const workerRosterMaxPage = 50

// readWorkerRosterLogged reads one page of the principal's workers and writes the
// read's one log line (worker_roster_trace.go). ReadWorkerRoster (worker_roster_budget.go) decides how long a caller waits for it.
func (s *Store) readWorkerRosterLogged(ctx context.Context, principal, parentConversationID seam.OpaqueID, rawCursor string, limit int) (seam.WorkerRosterPage, error) {
	started, trace := time.Now(), &rosterTrace{}
	page, err := s.readWorkerRosterPage(ctx, principal, parentConversationID, rawCursor, limit, trace)
	err = rosterTypedMissing(err)
	s.logRosterRead(principal, parentConversationID, rawCursor, limit, page, trace, started, err)
	return page, err
}

func (s *Store) readWorkerRosterPage(ctx context.Context, principal, parentConversationID seam.OpaqueID, rawCursor string, limit int, trace *rosterTrace) (seam.WorkerRosterPage, error) {
	page := seam.WorkerRosterPage{Rows: []seam.WorkerRosterRow{}, ObservedAt: time.Now().UTC()}
	if s == nil || s.homes == nil || limit < 1 || limit > workerRosterMaxPage {
		return page, fmt.Errorf("worker roster read requires a page size 1..%d", workerRosterMaxPage)
	}
	if !boundedIdentity(string(principal), 512) {
		return page, admissionProtocol("worker_roster_principal", "The worker roster needs an exact operator principal. Refresh the host connection and try again.")
	}
	if parentConversationID != "" && !boundedIdentity(string(parentConversationID), 512) {
		return page, admissionProtocol("worker_roster_parent", "The worker roster parent conversation is invalid.")
	}
	root, err := s.childCapturePendingRoot()
	if err != nil {
		return page, err
	}
	cursor, err := parseWorkerRosterCursor(rawCursor, principal, parentConversationID)
	if err != nil {
		return page, err
	}
	var after time.Time
	if cursor.CreatedAt != "" {
		after, err = time.Parse(time.RFC3339Nano, cursor.CreatedAt)
		if err != nil {
			return page, admissionProtocol("worker_roster_cursor", "The worker roster cursor is invalid.")
		}
	}
	walk, err := s.rosterWalkInventory(ctx, cursor.WalkID, trace)
	if err != nil {
		return page, err
	}
	origins, scanned := walk.origins, walk.envelopes
	var scope map[seam.OpaqueID]bool
	if parentConversationID != "" {
		parents, scopeErr := recordedConversationPredecessors(ctx, parentConversationID)
		if scopeErr != nil {
			return page, scopeErr
		}
		scope = make(map[seam.OpaqueID]bool, len(parents))
		for _, id := range parents {
			scope[id] = true
		}
	}
	type item struct {
		rec              childOriginRecord
		created          string
		title            string
		metadataRevision int64
		parentMeta       string
		chatGone         bool
	}
	list := make([]item, 0, limit+1)
	// Newest first: origins are oldest first, and a reader that stops early (or a person who opens the list)
	// sees the children started last. A cursor continues with the children created before its row.
	for at := len(origins) - 1; at >= 0; at-- {
		rec := origins[at]
		if err := ctx.Err(); err != nil {
			return page, err
		}
		adm := rec.Admission
		if adm.Producer.PrincipalID != principal {
			continue
		}
		created := adm.CreatedAt.UTC().Format(time.RFC3339Nano)
		if scope != nil && !scope[adm.Source.ConversationID] {
			continue
		}
		if cursor.CreatedAt != "" && !(adm.CreatedAt.Before(after) || (adm.CreatedAt.Equal(after) && adm.WorkOriginID < cursor.WorkOriginID)) {
			continue
		}
		title, revision, parentMeta, metaErr := joinConversationMeta(ctx, adm.Child.ConversationID)
		chatGone := false
		if metaErr != nil {
			if checkPendingChildCaptureOrigin(root, adm.WorkOriginID) == nil {
				if chatGone = s.rosterChatGone(adm, metaErr); !chatGone {
					return page, metaErr
				}
			}
			title, revision, parentMeta = rec.Command.Title, 0, ""
		}
		list = append(list, item{rec: rec, created: created, title: title, metadataRevision: revision, parentMeta: parentMeta, chatGone: chatGone})
		if len(list) > limit {
			break
		}
	}
	page.Available = true
	if len(list) > limit {
		list = list[:limit]
		last := list[len(list)-1]
		page.NextCursor, err = makeWorkerRosterCursor(workerRosterCursor{PrincipalID: principal, ParentConversationID: parentConversationID,
			CreatedAt: last.created, WorkOriginID: last.rec.Admission.WorkOriginID, WalkID: walk.id})
		if err != nil {
			return seam.WorkerRosterPage{}, err
		}
	}
	appendRow := func(row seam.WorkerRosterRow) {
		pendingWorkerRosterRow(root, &row)
		applyRosterAbandoned(&row)
		page.Rows = append(page.Rows, row)
	}
	checkedRuns := make(map[seam.WorkProducerIdentity]seam.WorkerRosterRunStatus)
	for _, x := range list {
		admission := x.rec.Admission
		row := seam.WorkerRosterRow{WorkOriginID: admission.WorkOriginID, AdmissionOperationID: admission.OperationID, ConversationID: admission.Child.ConversationID, StandingAgentID: admission.Child.StandingAgentID, ParentConversationID: admission.Source.ConversationID, RootConversationID: admission.RootConversationID, Title: x.title, MetadataRevision: x.metadataRevision, ChatGone: x.chatGone, State: seam.WorkerRosterAdmitted, Reason: "child_admitted_no_invocation", CreatedAt: admission.CreatedAt}
		if rm := x.rec.Command.RouteModel; rm != nil {
			row.RequestedModel = rm.VendorModelID
		}
		row.Upstream = x.rec.Command.Upstream
		if pendingWorkerRosterRow(root, &row) {
			appendRow(row)
			continue
		}
		inv, invErr := readLatestWorkInvocation(ctx, admission.WorkOriginID, s.transcriptFiles)
		if invErr != nil && !isWorkInvocationMissing(invErr) {
			return seam.WorkerRosterPage{}, invErr
		}
		if invErr == nil {
			row.OperationID = inv.Invocation.Accepted.OperationID
			row.InvocationSequence = inv.Invocation.Sequence
			acceptedAt := inv.Invocation.CreatedAt
			row.AcceptedAt = &acceptedAt
			if inv.Invocation.Accepted.SelectedRouteModel != nil {
				row.ActualModel = inv.Invocation.Accepted.SelectedRouteModel.VendorModelID
			}
			if err := readOriginalWorkResult(ctx, &inv, s.transcriptFiles); err != nil {
				return seam.WorkerRosterPage{}, err
			}
		}
		// A retained-only row has no invocation, producer capability or live
		// stop to inspect. Its assignment and the DAG owner's exact read suffice.
		if invErr != nil && s.childLoadedAtStart(admission.WorkOriginID) {
			if err := s.projectRetainedWorker(ctx, &row, x.rec, scanned, trace, checkedRuns); err != nil {
				return seam.WorkerRosterPage{}, err
			}
			appendRow(row)
			continue
		}
		producer, openErr := s.openWorkerRosterProducer(ctx, admission.Producer)
		if openErr != nil {
			handled, err := s.projectRosterDAGRun(ctx, &row, x.rec, openErr, scanned, trace, checkedRuns)
			if err != nil {
				return seam.WorkerRosterPage{}, err
			}
			if handled {
				appendRow(row)
				continue
			}
		}
		if invErr == nil {
			if openErr != nil {
				missing, missingErr := workerRosterProducerResourceMissing(ctx, principal, admission, openErr)
				if missingErr != nil {
					return seam.WorkerRosterPage{}, missingErr
				}
				if !missing {
					return seam.WorkerRosterPage{}, openErr
				}
				operatorStop, factsErr := readWorkerRosterMissingParentFacts(ctx, s, admission, &inv, &row)
				if factsErr != nil {
					return seam.WorkerRosterPage{}, factsErr
				}
				if inv.Invocation.Result != nil {
					projectRosterTerminal(&row, inv.Invocation.Result, inv.Invocation.TerminalAt)
				} else if err := s.projectRosterJob(&row, scanned, trace); err != nil {
					return seam.WorkerRosterPage{}, err
				}
				projectRosterOperatorStop(&row, inv.Invocation.Result, operatorStop, row.RolloverCommandID, true)
				appendRow(row)
				continue
			}
			execution, executionErr := s.ReadWorkExecution(ctx, producer, admission.WorkOriginID)
			if executionErr != nil && !isExecutionEnrollmentMissing(executionErr) && !s.rosterTargetGone(ctx, &row, execution.Enrollment.Target.ConversationID, executionErr) {
				return seam.WorkerRosterPage{}, executionErr
			}
			if executionErr == nil {
				currentTarget := execution.CurrentTarget
				row.CurrentTarget = &currentTarget
				row.RolloverPending = execution.RolloverPending
				row.RolloverCommandID = execution.RolloverCommandID
			}
			if inv.Invocation.Result != nil {
				projectRosterTerminal(&row, inv.Invocation.Result, inv.Invocation.TerminalAt)
			} else {
				row.State = seam.WorkerRosterUnavailable
				row.Reason = "no_live_observation"
			}
			observeRosterActivity(ctx, s, &row)
			if executionErr == nil && execution.OperatorStop != nil {
				projectRosterOperatorStop(&row, inv.Invocation.Result, execution.OperatorStop, execution.RolloverCommandID, false)
			}
		} else {
			if openErr != nil {
				missing, missingErr := workerRosterProducerResourceMissing(ctx, principal, admission, openErr)
				if missingErr != nil {
					return seam.WorkerRosterPage{}, missingErr
				}
				if !missing {
					return seam.WorkerRosterPage{}, openErr
				}
				stop, stopErr := readChildStopForIdentity(ctx, s, admission.Producer, admission.WorkOriginID)
				if stopErr != nil {
					return seam.WorkerRosterPage{}, stopErr
				}
				if stop != nil {
					projectRosterPreAdmissionStop(&row, stop)
				} else if err := s.projectRosterJob(&row, scanned, trace); err != nil {
					return seam.WorkerRosterPage{}, err
				}
				appendRow(row)
				continue
			}
			stop, stopErr := readChildStop(ctx, producer, admission.WorkOriginID)
			if stopErr != nil {
				return seam.WorkerRosterPage{}, stopErr
			}
			projectRosterPreAdmissionStop(&row, stop)
		}
		appendRow(row)
	}
	// Each row is what its worker showed while this page was read. A worker
	// that changes during the read is shown as changed by the next read.
	if err := ctx.Err(); err != nil {
		return seam.WorkerRosterPage{}, err
	}
	s.rosterWalkServed(walk, principal, parentConversationID, len(page.Rows), page.NextCursor != "")
	return page, nil
}

func isExecutionEnrollmentMissing(err error) bool {
	var typed seam.TypedError
	return errors.As(err, &typed) && typed.UnderlyingCause.Type == "execution_enrollment_missing"
}

func rosterActiveState(state seam.ActiveWorkState) seam.WorkerRosterState {
	switch state {
	case seam.ActiveWorkQueued:
		return seam.WorkerRosterQueued
	case seam.ActiveWorkRunning:
		return seam.WorkerRosterRunning
	case seam.ActiveWorkOperatorWait:
		return seam.WorkerRosterOperatorWait
	case seam.ActiveWorkCancelling:
		return seam.WorkerRosterCancelling
	default:
		return seam.WorkerRosterState(state)
	}
}
func rosterOutcome(outcome seam.Outcome) seam.WorkerRosterState {
	switch outcome {
	case seam.OutcomeCompleted:
		return seam.WorkerRosterCompleted
	case seam.OutcomeFailed:
		return seam.WorkerRosterFailed
	case seam.OutcomeCancelled:
		return seam.WorkerRosterCancelled
	case seam.OutcomeHeld:
		return seam.WorkerRosterHeld
	case seam.OutcomeInterrupted:
		return seam.WorkerRosterInterrupted
	default:
		return seam.WorkerRosterState(outcome)
	}
}
