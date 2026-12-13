package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Orders the accepted journal insertion and transcript admission with goal
// start publication and its goal file save. No goal callbacks run while an
// admission owns this mutex.
var acceptedWorkShards [1024]sync.Mutex

func acceptedWorkShard(conversation seam.OpaqueID) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(conversation))
	return int(h.Sum32() % uint32(len(acceptedWorkShards)))
}

// A bounded set of locks orders each conversation independently. A chain read
// takes its distinct shards in stable order; unrelated chats normally proceed.
func lockAcceptedWork(conversations ...seam.OpaqueID) func() {
	indices := make(map[int]bool, len(conversations))
	for _, conversation := range conversations {
		indices[acceptedWorkShard(conversation)] = true
	}
	ordered := make([]int, 0, len(indices))
	for index := range indices {
		ordered = append(ordered, index)
	}
	sort.Ints(ordered)
	for _, index := range ordered {
		acceptedWorkShards[index].Lock()
	}
	return func() {
		for i := len(ordered) - 1; i >= 0; i-- {
			acceptedWorkShards[ordered[i]].Unlock()
		}
	}
}

const factGoalAcceptedWorkStart = "goal_accepted_work_start"

type goalAcceptedWorkStart struct {
	Version     int                         `json:"version"`
	GoalID      seam.OpaqueID               `json:"goal_id"`
	Token       seam.OpaqueID               `json:"token"`
	Target      seam.ConversationCoordinate `json:"target"`
	Overlapping []string                    `json:"overlapping_operations,omitempty"`
}

func (s *Store) WithGoalAcceptedWorkStart(ctx context.Context, goalID seam.OpaqueID, target seam.ConversationCoordinate, commit func(seam.OpaqueID) error) error {
	unlock := lockAcceptedWork(target.ConversationID)
	defer unlock()
	files, err := settledFiles(s.transcriptFiles)
	if err != nil {
		return commit("")
	}
	start := goalAcceptedWorkStart{Version: 1, GoalID: goalID, Token: seam.NewOpaqueID(), Target: target}
	seen := make(map[string]bool)
	for _, id := range openAdmissions(files, string(target.ConversationID)) {
		seen[id] = true
		start.Overlapping = append(start.Overlapping, id)
	}
	for _, in := range activeIntentsFor(string(target.ConversationID)) {
		if !seen[in.OperationID] {
			start.Overlapping = append(start.Overlapping, in.OperationID)
		}
	}
	if err = files.AppendFact(ctx, string(target.ConversationID), factGoalAcceptedWorkStart, start); err != nil {
		s.log.Warn("goal.accepted_work.start_unavailable", "module", "conversation", "goal_id", goalID,
			"conversation_id", target.ConversationID, "cause_type", fmt.Sprintf("%T", err), "cause", err.Error())
		return commit("")
	}
	return commit(start.Token)
}

// openAdmissions are the operations the conversation's read window admitted
// with no result yet.
func openAdmissions(files *TranscriptFiles, conversation string) []string {
	defer files.lockConv(conversation, "goal_open_admissions")()
	state, _, _, err := files.state(conversation)
	if err != nil {
		return nil
	}
	admitted, closed := map[string]bool{}, map[string]bool{}
	for _, line := range state.ordered {
		switch line.Kind {
		case "admission":
			admitted[line.OperationID] = true
		case "result":
			closed[line.OperationID] = true
		}
	}
	var out []string
	for id := range admitted {
		if !closed[id] {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

type goalAcceptedOperation struct {
	conversation string
}

// collectGoalAdmissions keeps the admissions accepted at conversation
// generation from or later, read from the newest line back.
func collectGoalAdmissions(ctx context.Context, files *TranscriptFiles, conversation seam.OpaqueID, from int64, operations map[string]goalAcceptedOperation) error {
	_, transcriptID, err := files.path(string(conversation))
	if err != nil {
		return err
	}
	_, err = files.scanTranscriptNewest(ctx, string(conversation), transcriptID, "goal_admissions", time.Time{}, func(line transcriptFileLine, _ bool) bool {
		if (line.Kind == "admission" || line.Kind == "message") && line.ConversationGeneration < from {
			return false
		}
		if line.Kind == "admission" {
			operations[line.OperationID] = goalAcceptedOperation{conversation: string(conversation)}
		}
		return true
	})
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// coveredGoalAdmissions keeps the admissions after the goal's start marker in
// its original conversation, read from the newest line back to the marker, or
// every admission of a successor conversation.
func coveredGoalAdmissions(ctx context.Context, files *TranscriptFiles, target seam.ConversationCoordinate, _ seam.OpaqueID, token seam.OpaqueID, original bool, operations map[string]goalAcceptedOperation, _ map[string]bool) error {
	conversation := string(target.ConversationID)
	_, transcriptID, err := files.path(conversation)
	if err != nil {
		return err
	}
	_, err = files.scanTranscriptNewest(ctx, conversation, transcriptID, "goal_covered_admissions", time.Time{}, func(line transcriptFileLine, _ bool) bool {
		if original && line.Kind == factKinds && line.Fact == factGoalAcceptedWorkStart {
			var start goalAcceptedWorkStart
			if json.Unmarshal(line.Value, &start) == nil && start.Token == token {
				for _, id := range start.Overlapping {
					operations[id] = goalAcceptedOperation{conversation: conversation}
				}
				return false
			}
		}
		if line.Kind == "admission" {
			operations[line.OperationID] = goalAcceptedOperation{conversation: conversation}
		}
		return true
	})
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
