package runartifacts

import (
	"crypto/sha256"
	"encoding/hex"

	"os/exec"

	"strings"

	"testing"
)

func costGit(t testing.TB, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "core.autocrlf=false", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func costDigest(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }
