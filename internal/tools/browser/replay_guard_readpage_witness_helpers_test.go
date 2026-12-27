package browser

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/tools"
)

func dispatch(t *testing.T, logs *lockedLog, f *Family, args map[string]any) witnessCall {
	t.Helper()
	raw, _ := json.Marshal(args)
	mark, started := logs.mark(), time.Now()
	ctx := tools.WithExecutionContext(context.Background(), tools.ExecutionContext{OperationID: "op-witness"})
	result, err := f.Dispatch(ctx, tools.ToolCall{ID: "call-witness", Arguments: raw})
	call := witnessCall{err: err, ms: time.Since(started).Milliseconds()}
	call.lines = logs.since(mark)
	if err != nil {
		return call
	}
	if len(result.Blocks) != 1 {
		t.Fatalf("result has %d blocks", len(result.Blocks))
	}
	if err := json.Unmarshal(result.Blocks[0].Data, &call.payload); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	return call
}

type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) mark() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Len()
}

func (l *lockedLog) since(mark int) []logLine {
	l.mu.Lock()
	text := l.buf.String()[mark:]
	l.mu.Unlock()
	var out []logLine
	for _, row := range strings.Split(text, "\n") {
		if strings.TrimSpace(row) == "" {
			continue
		}
		var line logLine
		if json.Unmarshal([]byte(row), &line) == nil {
			_ = json.Unmarshal([]byte(row), &line.raw)
			out = append(out, line)
		}
	}
	return out
}

func (l *lockedLog) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

type logLine struct {
	Level string `json:"level"`
	Msg   string `json:"msg"`
	raw   map[string]any
}

type witnessCall struct {
	payload map[string]any
	err     error
	lines   []logLine
	ms      int64
}

func (c witnessCall) str(key string) string {
	value, _ := c.payload[key].(string)
	return value
}

func (c witnessCall) num(key string) int {
	value, _ := c.payload[key].(float64)
	return int(value)
}

func (c witnessCall) items(key string) []any {
	value, _ := c.payload[key].([]any)
	return value
}
