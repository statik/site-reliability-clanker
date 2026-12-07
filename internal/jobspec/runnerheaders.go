package jobspec

// HTTP headers with which a runner proves which runner it is, when the core cannot tell it by
// its network address: a Cloud Run job reaches the core through the internal load balancer.
// Only the first fetch of the job carries them. The core checks them (dispatch.Verifier)
// before it gives the job and a runner key, and each later request carries the runner key
// instead.
const (
	// RunnerIdentityHeader carries a Google ID token of the account of the runner, with the
	// URL of the core as its audience. It is a secret: no log line or error may hold it.
	RunnerIdentityHeader = "Clanker-Runner-Identity"
	// RunnerExecutionHeader carries the name of the Cloud Run execution of the runner, from
	// the variable CLOUD_RUN_EXECUTION.
	RunnerExecutionHeader = "Clanker-Runner-Execution"
)
