package conversation

import (
	"encoding/json"
	"fmt"
	"github.com/jeffpierce/gormlin/internal/seam"
	"time"
)

// ---- the corpus ----

type corpusBuilder struct {
	id    string
	lines []transcriptFileLine
}

var corpusEpoch = time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)

func (b *corpusBuilder) put(l transcriptFileLine) {
	transcriptID, _ := TranscriptID(b.id)
	l.Version, l.ConversationID, l.TranscriptID = transcriptFileVersion, b.id, transcriptID
	if l.EntryID == "" {
		l.EntryID = fmt.Sprintf("e-%03d", len(b.lines))
	}
	if l.At.IsZero() {
		l.At = corpusEpoch.Add(time.Duration(len(b.lines)) * time.Second)
	}
	b.lines = append(b.lines, l)
}

func (b *corpusBuilder) fact(name string, value any) {
	raw, _ := json.Marshal(value)
	b.put(transcriptFileLine{Kind: factKinds, Fact: name, Value: raw})
}

func (b *corpusBuilder) head(headID string, gen int64, messageID string) {
	b.fact(factHead, makeHead(b.id, headID, gen, messageID, corpusEpoch))
}

func (b *corpusBuilder) start() {
	b.fact(factRoot, ConversationRoot{StandingAgentID: "agent:corpus", CreatedAt: corpusEpoch})
	b.fact(factMeta, ConversationMeta{Title: "T", TitleSource: "operator", Revision: 1, RootID: b.id})
	b.head("h0-"+b.id, 0, "")
}

// body is one message line. legacy bodies carry no operation and the
// generation/role entry id older writers used.
func (b *corpusBuilder) body(role string, gen int64, op, messageID string, legacy bool) {
	content, _ := json.Marshal(seam.Content{Blocks: []seam.ContentBlock{{Type: "text", Text: role + " " + messageID + " \u00e9\u4e2d"}}})
	entry := operationMessageEntryID(b.id, op, gen, role)
	if legacy {
		entry, op = messageEntryID(b.id, gen, role), ""
	}
	message := &TranscriptFileMessage{MessageID: messageID, ConversationID: b.id, Generation: gen, Role: role, OperationID: op,
		CreatedAt: corpusEpoch, Content: content}
	if role == "user" {
		message.InboxItems = []seam.InboxItem{{ItemID: seam.OpaqueID("item-" + messageID), ConversationID: seam.OpaqueID(b.id), Origin: "operator",
			Content: seam.TextContent("queued"), State: "pending", CreatedAt: corpusEpoch}}
	}
	b.put(transcriptFileLine{EntryID: entry, Kind: "message", OperationID: op, Role: role, ConversationGeneration: gen, Message: message})
}

func (b *corpusBuilder) admission(op string, gen int64) {
	accepted, _ := json.Marshal(map[string]any{"operation_id": op})
	b.put(transcriptFileLine{Kind: "admission", OperationID: op, ConversationGeneration: gen, Accepted: accepted})
}

// result is a result line; set overrides or adds fields of its payload.
func (b *corpusBuilder) result(op string, gen int64, headID, messageID string, set map[string]any) {
	payload := map[string]any{"conversation_id": b.id, "operation_id": op, "outcome": "completed"}
	if headID != "" {
		payload["conversation_head_id"] = headID
		payload["conversation_generation"] = gen
		payload["message_id"] = messageID
	}
	for k, v := range set {
		payload[k] = v
	}
	raw, _ := json.Marshal(payload)
	b.put(transcriptFileLine{EntryID: resultEntryID(b.id, op, gen) + fmt.Sprint(len(b.lines)), Kind: "result", OperationID: op, ConversationGeneration: gen, Result: raw})
}

// turn is one committed turn as the store writes it: admission, both bodies,
// the result that publishes them, and the trailing head fact.
func (b *corpusBuilder) turn(gen int64) {
	op, user := fmt.Sprintf("op-%d", gen), fmt.Sprintf("u-%d", gen)
	b.admission(op, gen-1)
	b.body("user", gen, op, user, false)
	b.body("assistant", gen, op, fmt.Sprintf("a-%d", gen), false)
	b.result(op, gen, fmt.Sprintf("h%d-%s", gen, b.id), user, nil)
	b.head(fmt.Sprintf("h%d-%s", gen, b.id), gen, fmt.Sprintf("a-%d", gen))
}

func transcriptCorpus() map[string]func(id string) []transcriptFileLine {
	build := func(f func(b *corpusBuilder)) func(id string) []transcriptFileLine {
		return func(id string) []transcriptFileLine {
			b := &corpusBuilder{id: id}
			f(b)
			return b.lines
		}
	}
	return map[string]func(id string) []transcriptFileLine{
		"empty": build(func(b *corpusBuilder) {}),
		"facts_only": build(func(b *corpusBuilder) {
			b.start()
			b.fact("native_session", map[string]string{"session": "s1"})
			b.fact("native_session", map[string]string{"session": "s2"})
		}),
		"three_turns": build(func(b *corpusBuilder) {
			b.start()
			b.turn(1)
			b.turn(2)
			b.turn(3)
		}),
		"failed_and_cancelled_turns": build(func(b *corpusBuilder) {
			b.start()
			b.turn(1)
			b.admission("op-fail", 1)
			b.result("op-fail", 1, "", "", map[string]any{"outcome": "failed"}) // terminal-only observation
			b.admission("op-cancel", 1)
			b.result("op-cancel", 0, "h-cancel", "", map[string]any{"outcome": "cancelled"}) // head named, nothing to commit
			b.turn(2)
			b.admission("op-open", 2) // admitted, never finished
		}),
		"first_head_from_result": build(func(b *corpusBuilder) {
			b.fact(factRoot, ConversationRoot{StandingAgentID: "agent:corpus", CreatedAt: corpusEpoch})
			b.admission("op-0", 0)
			b.result("op-0", 0, "h-first", "", nil)
			b.turn(1)
		}),
		"legacy_generation_keyed_bodies": build(func(b *corpusBuilder) {
			b.start()
			for g := int64(1); g <= 3; g++ {
				b.body("user", g, "", fmt.Sprintf("lu-%d", g), true)
				b.body("assistant", g, "", fmt.Sprintf("la-%d", g), true)
				b.head(fmt.Sprintf("lh%d", g), g, fmt.Sprintf("la-%d", g))
			}
		}),
		"copied_history_then_new_turn": build(func(b *corpusBuilder) {
			b.start()
			for g := int64(1); g <= 2; g++ {
				b.body("user", g, "", fmt.Sprintf("cu-%d", g), true)
				b.body("assistant", g, "", fmt.Sprintf("ca-%d", g), true)
				b.head(fmt.Sprintf("ch%d", g), g, fmt.Sprintf("ca-%d", g))
			}
			b.turn(3)
		}),
		"older_head_fact_after_result_is_ignored": build(func(b *corpusBuilder) {
			b.start()
			b.turn(1)
			b.turn(2)
			b.head("h1-"+b.id, 1, "a-1")
			b.head("h0-"+b.id, 0, "")
		}),
		"duplicate_result_for_a_committed_pair": build(func(b *corpusBuilder) {
			b.start()
			b.turn(1)
			b.result("op-1", 1, "h1-"+b.id, "u-1", nil)
		}),
		"body_written_after_its_result": build(func(b *corpusBuilder) {
			b.start()
			b.result("op-1", 1, "h1-"+b.id, "u-1", nil) // refused: no pair precedes it
			b.body("user", 1, "op-1", "u-1", false)
			b.body("assistant", 1, "op-1", "a-1", false)
			b.turn(2)
		}),
		"head_fact_commits_operation_bodies": build(func(b *corpusBuilder) {
			b.start()
			b.body("user", 1, "op-1", "u-1", false)
			b.body("assistant", 1, "op-1", "a-1", false)
			b.head("h1", 1, "a-1") // refused: only a result publishes operation bodies
			b.turn(2)
		}),
		"head_fact_without_its_pair": build(func(b *corpusBuilder) {
			b.start()
			b.head("h1", 1, "a-missing")
			b.turn(1)
		}),
		"generation_jump": build(func(b *corpusBuilder) {
			b.start()
			b.body("user", 2, "op-2", "u-2", false)
			b.body("assistant", 2, "op-2", "a-2", false)
			b.result("op-2", 2, "h2", "u-2", nil)
		}),
		"ambiguous_assistant_evidence": build(func(b *corpusBuilder) {
			b.start()
			b.body("user", 1, "op-1", "u-1", false)
			b.body("assistant", 1, "op-1", "a-1", false)
			b.lines = append(b.lines, b.lines[len(b.lines)-1])
			b.lines[len(b.lines)-1].EntryID = "dup-assistant"
			b.lines[len(b.lines)-1].Message = &TranscriptFileMessage{MessageID: "a-1b", ConversationID: b.id, Generation: 1, Role: "assistant", OperationID: "op-1", CreatedAt: corpusEpoch, Content: json.RawMessage(`{"blocks":[]}`)}
			b.result("op-1", 1, "h1", "u-1", nil)
		}),
		"ambiguous_user_input": build(func(b *corpusBuilder) {
			b.start()
			b.body("user", 1, "op-1", "u-1", false)
			b.body("user", 1, "op-1", "u-1b", false)
			b.lines[len(b.lines)-1].EntryID = "dup-user"
			b.body("assistant", 1, "op-1", "a-1", false)
			b.result("op-1", 1, "h1", "u-1", nil)
		}),
		"result_names_another_message": build(func(b *corpusBuilder) {
			b.start()
			b.body("user", 1, "op-1", "u-1", false)
			b.body("assistant", 1, "op-1", "a-1", false)
			b.result("op-1", 1, "h1", "u-other", nil)
		}),
		"conflicting_generation_coordinates": build(func(b *corpusBuilder) {
			b.start()
			b.body("user", 1, "op-1", "u-1", false)
			b.body("assistant", 1, "op-1", "a-1", false)
			b.result("op-1", 1, "h1", "u-1", map[string]any{"conversation_generation": 2})
		}),
		"result_for_another_conversation": build(func(b *corpusBuilder) {
			b.start()
			b.turn(1)
			b.result("op-x", 1, "hx", "ux", map[string]any{"conversation_id": "someone-else"})
			b.turn(2)
		}),
		"undecodable_result": build(func(b *corpusBuilder) {
			b.start()
			b.turn(1)
			b.put(transcriptFileLine{Kind: "result", OperationID: "op-bad", Result: json.RawMessage(`[1]`)})
			b.turn(2)
		}),
		"invalid_head_fact": build(func(b *corpusBuilder) {
			b.start()
			b.turn(1)
			raw, _ := json.Marshal(Head{ConversationID: "another", HeadID: "x", Generation: 5})
			b.put(transcriptFileLine{Kind: factKinds, Fact: factHead, Value: raw})
			b.turn(2)
		}),
		"long_conversation": build(func(b *corpusBuilder) {
			b.start()
			for g := int64(1); g <= 40; g++ {
				b.turn(g)
				if g%7 == 0 {
					b.admission(fmt.Sprintf("op-x%d", g), g)
					b.result(fmt.Sprintf("op-x%d", g), g, "", "", map[string]any{"outcome": "failed"})
				}
			}
		}),
	}
}
