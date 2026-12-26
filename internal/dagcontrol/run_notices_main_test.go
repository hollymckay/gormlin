package dagcontrol_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// gormlin_bugs 768: Main read the notice, the run could not save that, and Main
// is another conversation at the next start. The new Main is not told again,
// also when the old one is archived.
func TestANoticeReadInAFormerMainIsNotToldAgain(t *testing.T) {
	for _, action := range []string{"notice-main-moved", "notice-main-archived"} {
		t.Run(action, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "data")
			dir, git := repository(t)
			git("config", "--global", "filter.fail.smudge", "false")
			for _, process := range []string{"notice-refused", "notice-told", action, "notice-known"} {
				if process == "notice-known" {
					forgetAdmissions(t, root)
				}
				run := exec.Command(os.Args[0], "-test.run=^$")
				run.Env = append(os.Environ(), restartRoot+"="+root, restartWhen+"="+process, noticeWorkspace+"="+dir)
				if out, err := run.CombinedOutput(); err != nil {
					t.Fatalf("%s: %v\n%s", process, err, out)
				}
			}
		})
	}
}

// removeMain is what the second process does first.
func removeMain(action string) rigOption {
	return func(r *turnRig) {
		if action != "notice-archive" && action != "notice-delete" {
			return
		}
		r.early = func(r *turnRig) {
			main := func() seam.OpaqueID {
				route, err := r.conversations.ReadAgentRoute(r.ctx, seam.StandingAgentID)
				if err != nil {
					r.t.Fatal(err)
				}
				return route.Target.ConversationID
			}
			if err := r.conversations.RestoreDurableInbox(r.ctx); err != nil { // the notice waits in memory, as it does while Gormlin runs
				r.t.Fatal(err)
			}
			remove, old := r.conversations.ArchiveConversation, main()
			if action == "notice-delete" {
				remove = r.conversations.DeleteConversation
			}
			if _, err := remove(r.ctx, seam.ConversationArchiveCommand{ConversationID: old, By: "operator"}); err != nil {
				r.t.Fatal(err)
			}
			if r.parent.ConversationID = main(); r.parent.ConversationID == old {
				r.t.Fatal("the agent has no new Main")
			}
		}
	}
}
