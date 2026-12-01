package orchestrator

import (
	"context"
	"fmt"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/scrub"
)

// denials explains the access denials of the cloud in the whole log of a failed job with
// the hook Denials, and writes the reasons at the end of the log. It returns the reasons,
// scrubbed. A job that did not fail, a core without the hook and a job that was stopped
// explain nothing. The reasons never change the outcome of the job.
func (o *Orchestrator) denials(ctx context.Context, job Job, log *jobLog, jobErr error) []string {
	if jobErr == nil || o.Hooks.Denials == nil || ctx.Err() != nil {
		return nil
	}
	// The log keeps all that the runner printed, also the start of an output that the error
	// of the job cuts off.
	if err := log.Close(); err != nil {
		fmt.Fprintf(log, "\nThe access denials in this log are not explained: %v\n", err)
		return nil
	}
	output, err := o.JobLog(job.ID)
	if err != nil {
		fmt.Fprintf(log, "\nThe access denials in this log are not explained: %v\n", err)
		return nil
	}
	reasons := []string{}
	for _, reason := range o.Hooks.Denials(ctx, output+"\n"+jobErr.Error()) {
		reasons = append(reasons, scrub.Text(reason))
	}
	if len(reasons) > 0 {
		fmt.Fprintf(log, "\nWhy the cloud denied access:\n%s\n", strings.Join(reasons, "\n\n"))
	}
	return reasons
}
