package exec

import (
	"fmt"
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// rootExitNotice says in words what condition root_exited_descendants_running
// means: the command itself is done, with this exit status, and these processes
// it started are still running inside the same job.
func rootExitNotice(job seam.JobRecord, waiter seam.JobWaiter, n seam.JobRootExitNotice) string {
	names := make([]string, 0, len(n.Descendants))
	for _, d := range n.Descendants {
		if d.Image == "" {
			names = append(names, fmt.Sprintf("pid %d", d.PID))
		} else {
			names = append(names, fmt.Sprintf("%s (pid %d)", d.Image, d.PID))
		}
	}
	text := fmt.Sprintf("The command's own process exited with status %d at %s, but %d process(es) it started are still running in its job: %s. "+
		"They stay attached to job %s and are stopped if that job is cancelled. ", n.RootExitCode, n.RootExitedAt.Format("15:04:05Z07:00"),
		n.DescendantCount, strings.Join(names, ", "), job.JobID)
	if waiter.State == seam.JobWaiterTransferred {
		text += "This call stopped waiting for them after a short grace."
	}
	return text
}

// backgroundNotice tells the model, in words, what a transferred waiter means:
// the command is still running as a retained job, this turn no longer waits for
// it, its terminal result arrives later in this conversation as a job result
// naming the same job, and the move ended its time limit (from then on it runs
// like a background command until it ends or is cancelled). A command that
// ended just after the move already has its result here, and the job result
// still follows.
//
// When the job's output reached its quota, nothing is shown inline for a live
// job and the dropped part is gone for good, so the notice promises neither.
func backgroundNotice(job seam.JobRecord, waiter seam.JobWaiter, state seam.JobState, quotaLoss bool) string {
	if waiter.State != seam.JobWaiterTransferred {
		return ""
	}
	if state == seam.JobTerminal {
		return fmt.Sprintf("This command was moved to the background and ended right after; its result is above. "+
			"The same result also arrives in this conversation as a job result for job_id %s.", job.JobID)
	}
	if quotaLoss {
		return fmt.Sprintf("This command was moved to the background and is still running as job %s (attempt %s). "+
			"This turn no longer waits for it. It has no time limit now: it runs until it ends or is cancelled. "+
			"When it ends, its result is delivered to this conversation as a job result for job_id %s. "+
			"To stop it sooner, use the jobs tool, action cancel, with this job_id.", job.JobID, job.JobAttemptID, job.JobID)
	}
	return fmt.Sprintf("This command was moved to the background and is still running as job %s (attempt %s). "+
		"This turn no longer waits for it; stdout and stderr above are only the output so far. "+
		"It has no time limit now: it runs until it ends or is cancelled. "+
		"When it ends, its result is delivered to this conversation as a job result for job_id %s; "+
		"read its full output then with the jobs tool, action output. "+
		"To stop it sooner, use the jobs tool, action cancel, with this job_id.",
		job.JobID, job.JobAttemptID, job.JobID)
}
