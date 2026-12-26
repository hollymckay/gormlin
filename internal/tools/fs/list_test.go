package fs

import (
	"encoding/json"

	"testing"
)

func resultMap(t *testing.T, content string) map[string]interface{} {
	t.Helper()
	var result map[string]interface{}
	if err := json.Unmarshal([]byte(content), &result); err != nil {
		t.Fatalf("unmarshal result: %v; content=%q", err, content)
	}
	return result
}
