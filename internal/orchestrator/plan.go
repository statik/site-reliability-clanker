package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/broker"
	"github.com/statik/site-reliability-clanker/internal/drift"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
	"github.com/statik/site-reliability-clanker/internal/planfacts"
	"github.com/statik/site-reliability-clanker/internal/policy"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// pathLayers returns the set of layers of cloud that the changed paths touch by their
// place. A change to a shared module or to a deploy file of an application pack (its
// directory apps/<name>/ of the platform repository) touches the layer that uses it.
func pathLayers(cloud string, paths []string) map[string]bool {
	touched := map[string]bool{}
	stackPrefix := "platform/stacks/" + cloud + "/"
	for _, changed := range paths {
		switch {
		case strings.HasPrefix(changed, stackPrefix):
			layer, _, _ := strings.Cut(strings.TrimPrefix(changed, stackPrefix), "/")
			touched[layer] = true
		case strings.HasPrefix(changed, "platform/modules/shared/platform/"):
			touched["40-platform"] = true
		case strings.HasPrefix(changed, "platform/modules/shared/app/"):
			touched[AppLayer] = true
		case packDeployFile(changed) != "":
			touched[AppLayer] = true
		case strings.HasPrefix(changed, drift.Dir):
			for _, layer := range RulesLayers {
				touched[layer] = true
			}
		}
	}
	return touched
}

// refuseBootstrap returns the touched layers in apply order. On a cloud a change to layer
// 00-bootstrap is an error: an operator applies that layer with `clanker bootstrap`, and no
// agent role can apply it.
func refuseBootstrap(cloud string, touched map[string]bool) ([]string, error) {
	bootstrap := Layers[0]
	if touched[bootstrap] && (EnvConfig{Cloud: cloud}).OnCloud() {
		return nil, fmt.Errorf("the change touches layer %s of cloud %s, which the control "+
			"plane does not apply: there is no applier role for it. Apply it with `clanker "+
			"bootstrap --cloud %s`, and give its new outputs to the control plane", bootstrap,
			cloud, cloud)
	}
	return applyOrder(touched), nil
}

// applyOrder returns the layers of the set in apply order. A name that is not a layer is
// left out.
func applyOrder(touched map[string]bool) []string {
	layers := []string{}
	for _, layer := range Layers {
		if touched[layer] {
			layers = append(layers, layer)
		}
	}
	return layers
}

// moduleSource finds the local source of a module block, for example
// source = "../../../modules/aws/cluster".
var moduleSource = regexp.MustCompile(`(?m)^\s*source\s*=\s*"(\.\.?/[^"]+)"`)

// moduleLayers returns the set of layers of cloud whose stack at commit uses a local module
// that one of the paths changes. It reads the .tf files of the directory of each layer, not
// the tests below it.
func (o *Orchestrator) moduleLayers(cloud, commit string, paths []string) (map[string]bool,
	error) {
	touched := map[string]bool{}
	if !slices.ContainsFunc(paths, func(changed string) bool {
		return strings.HasPrefix(changed, "platform/modules/")
	}) {
		return touched, nil
	}
	stacks := "platform/stacks/" + cloud
	files, err := o.Forge.Files(PlatformRepo, commit, stacks)
	if err != nil {
		return nil, err
	}
	names, err := fs.Glob(files, stacks+"/*/*.tf")
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		content, err := fs.ReadFile(files, name)
		if err != nil {
			return nil, err
		}
		layer := path.Base(path.Dir(name))
		for _, match := range moduleSource.FindAllSubmatch(content, -1) {
			module := path.Join(path.Dir(name), string(match[1])) + "/"
			if slices.ContainsFunc(paths, func(changed string) bool {
				return strings.HasPrefix(changed, module)
			}) {
				touched[layer] = true
			}
		}
	}
	return touched, nil
}

// touchedLayers returns the set of layers of cloud that the changed paths touch, by their
// place or through a module that the stack of a layer at commit uses.
func (o *Orchestrator) touchedLayers(cloud, commit string, paths []string) (map[string]bool,
	error) {
	touched := pathLayers(cloud, paths)
	modules, err := o.moduleLayers(cloud, commit, paths)
	if err != nil {
		return nil, err
	}
	maps.Copy(touched, modules)
	return touched, nil
}

// changeLayers returns the layers that the work item of a pull request plans. The pull
// request of a release plans the layers that have state; any other change is refused when
// it touches layer 00-bootstrap on a cloud.
func (o *Orchestrator) changeLayers(wi WorkItem, commit string, paths []string) ([]string,
	error) {
	cloud := o.Envs[wi.Env].Cloud
	touched, err := o.touchedLayers(cloud, commit, paths)
	if err != nil {
		return nil, err
	}
	if wi.Kind == KindPackRemove {
		layers, err := refuseBootstrap(cloud, touched)
		slices.Reverse(layers)
		return layers, err
	}
	if wi.Kind != KindPlatformUpdate {
		return refuseBootstrap(cloud, touched)
	}
	scope, err := o.releaseScope(wi.Env, touched)
	return scope.planned, err
}

// AttachPull links a pull request to a work item and derives the layers from its diff. When
// it cannot, the work item fails with the reason, so that it does not wait in state
// Detected for a plan that never comes.
func (o *Orchestrator) AttachPull(id string, prID int64, actor string) (WorkItem, error) {
	wi, err := o.Get(id)
	if err != nil {
		return WorkItem{}, err
	}
	pr, paths, err := o.pullLayers(&wi, prID)
	if err != nil {
		return wi, o.fail(&wi, "orchestrator",
			fmt.Errorf("attach pull request %d to %s: %w", prID, id, err))
	}
	o.emit(audit.Event{Type: "pr.opened", Actor: pr.Author, Env: wi.Env, WorkItem: wi.ID,
		Summary: fmt.Sprintf("Pull request #%d: %s", pr.ID, pr.Title),
		Data: map[string]any{"pr": pr.ID, "repo": pr.Repo, "branch": pr.Branch,
			"commit": pr.HeadCommit, "paths": paths}})
	if err := o.setState(&wi, StateDrafting, actor, "pull request opened"); err != nil {
		return WorkItem{}, err
	}
	return wi, nil
}

// pullLayers gives the work item the pull request, its commits and the layers that its diff
// touches, and links the pull request to the work item. It returns the pull request and the
// changed paths.
func (o *Orchestrator) pullLayers(wi *WorkItem, prID int64) (forge.PullRequest, []string,
	error) {
	pr, err := o.Forge.RefreshPull(prID)
	if err != nil {
		return forge.PullRequest{}, nil, err
	}
	paths, err := o.Forge.ChangedPaths(pr.Repo, pr.BaseCommit, pr.HeadCommit)
	if err != nil {
		return forge.PullRequest{}, nil, err
	}
	if pr.Repo == RunbooksRepo {
		return pr, paths, o.pullFiles(wi, pr, paths)
	}
	layers, err := o.changeLayers(*wi, pr.HeadCommit, paths)
	if err != nil {
		return forge.PullRequest{}, nil, err
	}
	if len(layers) == 0 {
		return forge.PullRequest{}, nil, fmt.Errorf("the diff touches no layer of "+
			"environment %s", wi.Env)
	}
	if err := o.Forge.SetPullWorkItem(pr.ID, wi.ID); err != nil {
		return forge.PullRequest{}, nil, err
	}
	wi.Layers, wi.PRID, wi.Commit, wi.BaseCommit = layers, pr.ID, pr.HeadCommit, pr.BaseCommit
	if wi.Packs, err = o.packsOfChange(*wi, paths); err != nil {
		return forge.PullRequest{}, nil, err
	}
	return pr, paths, nil
}

// pullFiles gives a work item of the runbooks repository its pull request and its commits.
// It changes no layer.
func (o *Orchestrator) pullFiles(wi *WorkItem, pr forge.PullRequest, paths []string) error {
	if !RunbooksWork(*wi) {
		return fmt.Errorf("a work item of kind %s does not take a pull request of %s",
			wi.Kind, RunbooksRepo)
	}
	if len(paths) == 0 {
		return fmt.Errorf("pull request #%d changes no file of %s", pr.ID, RunbooksRepo)
	}
	if err := o.Forge.SetPullWorkItem(pr.ID, wi.ID); err != nil {
		return err
	}
	wi.Layers, wi.Packs = []string{}, []string{}
	wi.PRID, wi.Commit, wi.BaseCommit = pr.ID, pr.HeadCommit, pr.BaseCommit
	return nil
}

// layerJob returns a job for one layer of the work item, with the tree of its commit. The
// plan and the apply of one commit share one checkout on the runner. On a cloud the job
// names its state in the backend of the environment and gives the layer the common inputs
// of the platform contract. On the local target the runner keeps the state and the
// terraform.tfvars files of the stacks hold those inputs.
func (o *Orchestrator) layerJob(wi WorkItem, kind, layer string) (jobspec.Job, error) {
	env := o.Envs[wi.Env]
	variables, err := o.layerInputs(env)
	if err != nil {
		return jobspec.Job{}, err
	}
	spec := jobspec.Spec{Kind: kind, Env: wi.Env, Cloud: env.Cloud, Layer: layer,
		CheckoutID: wi.ID + "/" + wi.Commit, Variables: variables}
	if env.OnCloud() {
		if len(env.Backend) == 0 {
			return jobspec.Job{}, fmt.Errorf("%s of environment %s on %s: the control plane "+
				"has no state backend for the environment. Give it the outputs of layer "+
				"00-bootstrap", layer, wi.Env, env.Cloud)
		}
		spec.Backend = cloudBackend(env, layer)
	}
	archive, err := o.Forge.Archive(PlatformRepo, wi.Commit)
	if err != nil {
		return jobspec.Job{}, err
	}
	return jobspec.Job{Spec: spec, Checkout: archive}, nil
}

// cloudBackend returns the backend settings of a job for a layer of an environment on a
// cloud. The state key is that of the platform contract: the layers above read layer
// 00-bootstrap at <env>/00-bootstrap.tfstate in the bucket state_location of the region.
// On Google Cloud the backend takes a prefix, <env>/<layer>, and no key.
func cloudBackend(env EnvConfig, layer string) map[string]string {
	backend := maps.Clone(env.Backend)
	if env.Cloud == gcpCloud {
		backend["prefix"] = env.Name + "/" + layer
		return backend
	}
	backend["key"] = env.Name + "/" + layer + ".tfstate"
	return backend
}

// layerInputs returns the variables that a job of a layer of the environment gets. On the
// local target they are the shared variables, and the terraform.tfvars files of the
// stacks hold the inputs of the platform contract. On a cloud they have the revisions of
// the inputs of the host packs too, which the core keeps in its database.
func (o *Orchestrator) layerInputs(env EnvConfig) (map[string]string, error) {
	if !env.OnCloud() {
		return o.JobVariables, nil
	}
	variables := cloudVariables(env, o.JobVariables)
	revisions, err := o.hostRevisions(env.Name)
	if err != nil || len(revisions) == 0 {
		return variables, err
	}
	text, err := json.Marshal(revisions)
	if err != nil {
		return nil, fmt.Errorf("encode the revisions of the inputs of the host packs: %w", err)
	}
	variables[hostInputsVariable] = string(text)
	return variables, nil
}

// cloudVariables returns the variables of a job for a layer of an environment on a cloud:
// the shared variables, then the variables of the account of the environment, then the
// inputs of the platform contract.
func cloudVariables(env EnvConfig, shared map[string]string) map[string]string {
	variables := maps.Clone(shared)
	if variables == nil {
		variables = map[string]string{}
	}
	maps.Copy(variables, env.Variables)
	variables["TF_VAR_env_name"] = env.Name
	variables["TF_VAR_state_location"] = env.Backend["bucket"]
	variables["TF_VAR_region"] = env.Region
	if env.Cloud == gcpCloud {
		variables["TF_VAR_project_id"] = env.Project
	}
	return variables
}

// run gives the job to a runner and records the tool versions that the runner reports.
func (o *Orchestrator) run(ctx context.Context, job *Job, spec jobspec.Job) (jobspec.Result, error) {
	result, err := o.Runners.Run(ctx, spec)
	if result.ToolDigest != "" {
		job.ToolDigest = result.ToolDigest
		if _, dbErr := o.DB.Exec(`UPDATE jobs SET tool_digest = $1 WHERE id = $2`,
			result.ToolDigest, job.ID); dbErr != nil && err == nil {
			err = fmt.Errorf("record the tools of job %d: %w", job.ID, dbErr)
		}
	}
	return result, err
}

// policyModules reads the policy rules at the head of main of the runbooks repository.
func (o *Orchestrator) policyModules() (map[string]string, error) {
	head, err := o.Forge.Head(RunbooksRepo, "main")
	if err != nil {
		return nil, fmt.Errorf("find policies: %w", err)
	}
	return o.policyModulesAt(head)
}

// policyModulesAt reads the files of the directory policy/ at a commit of the runbooks
// repository: path to content.
func (o *Orchestrator) policyModulesAt(head string) (map[string]string, error) {
	entries, err := o.Forge.Tree(RunbooksRepo, head, "policy")
	if err != nil {
		return nil, fmt.Errorf("list policies: %w", err)
	}
	modules := map[string]string{}
	for _, entry := range entries {
		if entry.Type != "blob" {
			continue
		}
		source, err := o.Forge.ReadFile(RunbooksRepo, head, entry.Path)
		if err != nil {
			return nil, fmt.Errorf("read policy %s: %w", entry.Path, err)
		}
		modules[entry.Path] = source
	}
	return modules, nil
}

// ApprovalSettings reads the approval settings from the runbooks repository of f. A repository
// that has no settings file gives the settings of policy.Approvals with no file. A file
// that is not valid, and each other failure to read, is an error.
func ApprovalSettings(f *forge.Forge) (policy.Approvals, error) {
	source, err := f.ReadFile(RunbooksRepo, "main", policy.ApprovalsPath)
	if errors.Is(err, forge.ErrFileNotFound) {
		return policy.Approvals{}, nil
	}
	if err != nil {
		return policy.Approvals{}, fmt.Errorf("read the approval settings: %w", err)
	}
	return policy.ParseApprovals([]byte(source))
}

// ApproversRequired is the number of distinct approvers that a change of the tier needs
// now. It reads the approval settings at each call.
func (o *Orchestrator) ApproversRequired(tier string) (int, error) {
	approvals, err := ApprovalSettings(o.Forge)
	if err != nil {
		return 0, err
	}
	return approvals.Required(tier), nil
}

// MaintenanceWindows reads the maintenance windows from the runbooks repository of f. A
// repository that has no windows file has no windows. A file that is not valid, and each
// other failure to read, is an error.
func MaintenanceWindows(f *forge.Forge) (policy.Windows, error) {
	source, err := f.ReadFile(RunbooksRepo, "main", policy.WindowsPath)
	if errors.Is(err, forge.ErrFileNotFound) {
		return policy.Windows{}, nil
	}
	if err != nil {
		return policy.Windows{}, fmt.Errorf("read the maintenance windows: %w", err)
	}
	return policy.ParseWindows([]byte(source))
}

// windowsFor returns the maintenance windows that the work item must wait for now.
// Only tier T3 waits for a window. The first deployment of an environment does not
// wait: nothing runs there yet, so no user can see an interruption. It reads the
// windows file at each call.
func (o *Orchestrator) windowsFor(wi WorkItem) (policy.Windows, error) {
	if wi.Tier != "T3" || wi.Kind == KindBlankSlate || RunbooksWork(wi) {
		return policy.Windows{}, nil
	}
	return MaintenanceWindows(o.Forge)
}

// layerApplied reports whether the layer was applied and has outputs.
func (o *Orchestrator) layerApplied(env, layer string) bool {
	outputs, err := store.LayerOutputs(o.DB, env, layer)
	return err == nil && len(outputs) > 0
}

// canPlan reports whether the layer can be planned now. A layer reads the outputs of the
// layer below it, so the layer below must be applied first.
func (o *Orchestrator) canPlan(env, layer string) bool {
	index := slices.Index(Layers, layer)
	return index <= 0 || o.layerApplied(env, Layers[index-1])
}

// jobLog is the log of one job. It appends to the job row while the job runs, so the
// dashboard can show a job that is still in flight.
type jobLog struct {
	db  *sql.DB
	job int64

	mu      sync.Mutex
	pending []byte
	flushed time.Time
}

// logFlushInterval bounds how often a busy job writes its log to the database.
const logFlushInterval = 400 * time.Millisecond

// Write keeps the text and stores it when enough time passed since the last store.
func (l *jobLog) Write(text []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pending = append(l.pending, text...)
	if time.Since(l.flushed) < logFlushInterval {
		return len(text), nil
	}
	return len(text), l.flush()
}

// flush stores the pending text. The caller holds the lock.
func (l *jobLog) flush() error {
	if len(l.pending) == 0 {
		return nil
	}
	// PostgreSQL does not store a zero byte in a text column.
	text := strings.ReplaceAll(strings.ToValidUTF8(string(l.pending), "?"), "\x00", "")
	if _, err := l.db.Exec(`UPDATE jobs SET log = log || $1 WHERE id = $2`, text, l.job); err != nil {
		return fmt.Errorf("store log of job %d: %w", l.job, err)
	}
	l.pending, l.flushed = nil, time.Now()
	return nil
}

// Close stores what is left.
func (l *jobLog) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.flush()
}

func (o *Orchestrator) startJob(wi WorkItem, layer, kind, grantID string) (Job, *jobLog, error) {
	job := Job{WorkItem: wi.ID, Layer: layer, Kind: kind, Status: "running", GrantID: grantID,
		StartedAt: o.now()}
	err := o.DB.QueryRow(`INSERT INTO jobs (work_item, layer, kind, status, grant_id,
		tool_digest, started_at) VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING id`, job.WorkItem, job.Layer, job.Kind,
		job.Status, job.GrantID, job.ToolDigest, job.StartedAt).Scan(&job.ID)
	if err != nil {
		return Job{}, nil, fmt.Errorf("record job for %s %s: %w", wi.ID, layer, err)
	}
	return job, &jobLog{db: o.DB, job: job.ID}, nil
}

func (o *Orchestrator) endJob(job Job, log *jobLog, jobErr error) {
	status := "succeeded"
	if jobErr != nil {
		status = "failed"
		fmt.Fprintf(log, "\nJOB FAILED: %v\n", jobErr)
	}
	if err := log.Close(); err != nil {
		store.Unwritable(o.DB, "job table", err)
	}
	if _, err := o.DB.Exec(`UPDATE jobs SET status = $1, ended_at = $2 WHERE id = $3`, status,
		o.now(), job.ID); err != nil {
		store.Unwritable(o.DB, "job table", err)
	}
}

// planCredential gets a read-only credential for a plan job. On a cloud with an issuer
// every plan gets one: OpenTofu reads the state and the resources of the cloud for each
// layer. On the local target a layer that needs no cluster credential, or an environment
// without a cluster, gets an empty credential.
func (o *Orchestrator) planCredential(ctx context.Context, wi WorkItem, layer string) (
	broker.Grant, broker.Credential, error) {
	cloudIssuer := o.Envs[wi.Env].OnCloud() && o.Broker.HasIssuer()
	inCluster := o.layerApplied(wi.Env, "20-cluster") && slices.Index(Layers, layer) >= 3
	if !cloudIssuer && !inCluster {
		return broker.Grant{}, broker.Credential{}, nil
	}
	grant, err := o.Broker.Issue(broker.Request{WorkItem: wi.ID, Env: wi.Env, Layer: layer,
		Kind: broker.KindPlan, Tier: "T0", Duration: 15 * time.Minute})
	if err != nil {
		return broker.Grant{}, broker.Credential{}, err
	}
	cred, err := o.Broker.Exchange(ctx, grant, broker.Presentation{})
	return grant, cred, err
}

// planLayer runs plan and policy for one layer and stores the result.
func (o *Orchestrator) planLayer(ctx context.Context, wi WorkItem, layer string) (Plan, error) {
	if err := o.needsRunner(wi.Env); err != nil {
		return Plan{}, err
	}
	spec, err := o.layerJob(wi, jobspec.KindPlan, layer)
	if err != nil {
		return Plan{}, err
	}
	if err := o.inspection(wi, layer, &spec); err != nil {
		return Plan{}, err
	}
	grant, cred, err := o.planCredential(ctx, wi, layer)
	if err != nil {
		return Plan{}, err
	}
	if grant.ID != "" {
		defer func() {
			if err := o.Broker.Revoke(ctx, grant, "revoked"); err != nil {
				o.emit(audit.Event{Type: "grant.revoke_failed", Actor: "broker", Env: wi.Env,
					Layer: layer, WorkItem: wi.ID, Summary: err.Error()})
			}
		}()
	}
	job, logFile, err := o.startJob(wi, layer, "plan", grant.ID)
	if err != nil {
		return Plan{}, err
	}
	cred.Into(&spec.Spec)
	spec.Log = logFile
	plan, err := o.runPlan(ctx, wi, layer, spec, &job, logFile)
	denials := o.denials(ctx, job, logFile, err)
	o.endJob(job, logFile, err)
	if err != nil {
		data := map[string]any{"job": job.ID, "error": err.Error()}
		if len(denials) > 0 {
			data["denials"] = denials
		}
		o.emit(audit.Event{Type: "plan.failed", Actor: "runner", Env: wi.Env, Layer: layer,
			WorkItem: wi.ID, Summary: fmt.Sprintf("Plan of %s failed", layer), Data: data})
		return Plan{}, err
	}
	return plan, nil
}

func (o *Orchestrator) runPlan(ctx context.Context, wi WorkItem, layer string,
	spec jobspec.Job, job *Job, logFile *jobLog) (Plan, error) {
	result, err := o.run(ctx, job, spec)
	if err != nil {
		return Plan{}, err
	}
	// The hash that an approver agrees to is the hash of the bytes that are stored here,
	// and an apply gets exactly these bytes.
	sha := jobspec.SHA256(result.Plan)
	if len(result.Plan) == 0 || sha != result.PlanSHA256 {
		return Plan{}, fmt.Errorf("plan of %s: the runner reported hash %q for a plan of %d "+
			"bytes with hash %s", layer, result.PlanSHA256, len(result.Plan), sha)
	}
	facts, err := o.planFacts(wi, layer, result.PlanJSON)
	if err != nil {
		return Plan{}, err
	}
	modules, err := o.policyModules()
	if err != nil {
		return Plan{}, err
	}
	decision, err := policy.Evaluate(ctx, policy.Input{Kind: wi.Kind, Layer: layer,
		Env: wi.Env, PlanJSON: result.PlanJSON, Modules: modules})
	if err != nil {
		return Plan{}, err
	}
	fmt.Fprintf(logFile, "\npolicy: tier %s by rule %s\n", decision.Tier, decision.Rule)
	plan := Plan{WorkItem: wi.ID, Layer: layer, Commit: wi.Commit, SHA256: sha,
		Facts: facts, Policy: decision, CreatedAt: o.now(),
		Rehearsal: o.rehearse(ctx, wi, layer, facts, logFile)}
	if err := o.storePlan(&plan, result); err != nil {
		return Plan{}, err
	}
	if err := o.storeObjects(plan, result); err != nil {
		return Plan{}, err
	}
	o.emit(audit.Event{Type: "plan.created", Actor: "runner", Env: wi.Env, Layer: layer,
		WorkItem: wi.ID,
		Summary: fmt.Sprintf("Plan of %s: %d to add, %d to change, %d to destroy, %d to replace",
			layer, facts.Add, facts.Change, facts.Destroy, facts.Replace),
		Data: map[string]any{"job": job.ID, "commit": wi.Commit, "plan_sha256": plan.SHA256,
			"add": facts.Add, "change": facts.Change, "destroy": facts.Destroy,
			"replace": facts.Replace, "outputs": facts.Outputs, "tier": decision.Tier,
			"rule": decision.Rule, "tool_digest": job.ToolDigest}})
	o.reportRefusals(wi, plan, job.ID, logFile)
	return plan, nil
}

// planFacts reads the facts of a plan, checks that the plan stays in the scope of the work
// item, and adds the warnings of the versions of the application layer.
func (o *Orchestrator) planFacts(wi WorkItem, layer string, planJSON []byte) (
	planfacts.Facts, error) {
	facts, err := planfacts.Parse(planJSON)
	if err != nil {
		return planfacts.Facts{}, err
	}
	if err := o.checkScope(wi, layer, facts); err != nil {
		return planfacts.Facts{}, fmt.Errorf("plan of %s: %w", layer, err)
	}
	if layer == o.App.Layer {
		if facts.Warnings, err = o.versionWarnings(wi, planJSON); err != nil {
			return planfacts.Facts{}, fmt.Errorf("plan of %s: %w", layer, err)
		}
	}
	return facts, nil
}

// storePlan marks the earlier plans of the layer of the work item superseded and stores the
// plan with the bytes and the JSON form of the result. It sets the ID of the plan.
func (o *Orchestrator) storePlan(plan *Plan, result jobspec.Result) error {
	factsJSON, _ := json.Marshal(plan.Facts)
	decisionJSON, _ := json.Marshal(plan.Policy)
	rehearsalJSON := ""
	if plan.Rehearsal != nil {
		encoded, _ := json.Marshal(plan.Rehearsal)
		rehearsalJSON = string(encoded)
	}
	if _, err := o.DB.Exec(`UPDATE plans SET superseded = 1 WHERE work_item = $1 AND layer = $2`,
		plan.WorkItem, plan.Layer); err != nil {
		return fmt.Errorf("supersede old plans of %s %s: %w", plan.WorkItem, plan.Layer, err)
	}
	err := o.DB.QueryRow(`INSERT INTO plans (work_item, layer, commit_sha, plan_sha256,
		plan, plan_json, facts, policy, rehearsal, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING id`,
		plan.WorkItem, plan.Layer, plan.Commit, plan.SHA256, result.Plan, result.PlanJSON,
		string(factsJSON), string(decisionJSON), rehearsalJSON, plan.CreatedAt).Scan(&plan.ID)
	if err != nil {
		return fmt.Errorf("record plan of %s %s: %w", plan.WorkItem, plan.Layer, err)
	}
	return nil
}

// reportRefusals writes the refusals of the plan guard into the log of the plan job and the
// audit log. A plan without a refusal reports nothing.
func (o *Orchestrator) reportRefusals(wi WorkItem, plan Plan, job int64, logFile io.Writer) {
	if !plan.Policy.Refused() {
		return
	}
	for _, text := range plan.Policy.RefusalTexts() {
		fmt.Fprintf(logFile, "plan guard: refused: %s\n", text)
	}
	o.emit(audit.Event{Type: "plan.refused", Actor: "policy", Env: wi.Env, Layer: plan.Layer,
		WorkItem: wi.ID, Summary: refusal(plan).Error(),
		Data: map[string]any{"job": job, "plan_sha256": plan.SHA256,
			"refusals": plan.Policy.Refusals}})
}

// planAccepted plans one layer. Its error wraps errPlanRefused when the plan guard refused
// the plan.
func (o *Orchestrator) planAccepted(ctx context.Context, wi WorkItem, layer string) (
	Plan, error) {
	plan, err := o.planLayer(ctx, wi, layer)
	if err != nil {
		return Plan{}, err
	}
	return plan, refusal(plan)
}

// errPlanRefused means that the plan guard refused a plan because it reaches outside its
// environment. No approval covers such a plan, and the core does not apply it.
var errPlanRefused = errors.New("the plan guard refused the plan")

// refusal returns an error that wraps errPlanRefused when the plan guard refused the plan,
// and nil otherwise.
func refusal(plan Plan) error {
	if !plan.Policy.Refused() {
		return nil
	}
	return fmt.Errorf("%w of layer %s: %s", errPlanRefused, plan.Layer,
		strings.Join(plan.Policy.RefusalTexts(), "; "))
}

// failedBy names the actor of a failure: the policy for a refused plan, the orchestrator
// for a plan in an environment without a runner, the runner for the other failures of a job.
func failedBy(err error) string {
	switch {
	case errors.Is(err, errPlanRefused):
		return "policy"
	case errors.Is(err, ErrNoRunner):
		return "orchestrator"
	}
	return "runner"
}

// pinCommit gives a work item that has no commit yet the head of the main branch.
func (o *Orchestrator) pinCommit(wi *WorkItem) error {
	if wi.Commit != "" {
		return nil
	}
	head, err := o.Forge.Head(PlatformRepo, "main")
	if err != nil {
		return err
	}
	wi.Commit, wi.BaseCommit = head, head
	return nil
}

// planned is the result of the plans of a work item.
type planned struct {
	// tier and rule are the highest tier of the policy engine over the plans.
	tier, rule string
	// deferred are the layers that cannot be planned before the layer below them exists.
	deferred []string
	// changes is set when a plan changes a resource or an output.
	changes bool
	// rules is set when the pull request changes the rules of drift of the environment. Its
	// work item waits for approval also when its plans change nothing: the next plans keep
	// or ignore what the rules say.
	rules bool
}

// planLayers plans every layer of the work item that can be planned now, and stores a
// preview of each layer that is planned at apply time. A change of the rules of drift
// gets the floor of its tier (drift.Change.Floor).
func (o *Orchestrator) planLayers(ctx context.Context, wi WorkItem) (planned, error) {
	// A layer that waits for the layers below it would be planned at apply time, by a
	// runner too: without a runner the work item must not wait for an approval.
	if err := o.needsRunner(wi.Env); err != nil && len(wi.Layers) > 0 {
		return planned{}, err
	}
	change, err := o.rulesChange(wi)
	if err != nil {
		return planned{}, err
	}
	result := planned{tier: "T0", rule: "no-changes", deferred: []string{},
		rules: change.Changed()}
	for _, layer := range wi.Layers {
		if !o.canPlan(wi.Env, layer) {
			result.deferred = append(result.deferred, layer)
			continue
		}
		plan, err := o.planAccepted(ctx, wi, layer)
		if err != nil {
			return planned{}, err
		}
		result.changes = result.changes || plan.Facts.HasChanges()
		if plan.Policy.Tier > result.tier {
			result.tier, result.rule = plan.Policy.Tier, plan.Policy.Rule
		}
	}
	if len(result.deferred) > 0 && result.tier < "T3" {
		result.tier, result.rule = "T3", "deferred-layers"
	}
	if tier, rule := change.Floor(); tier > result.tier {
		result.tier, result.rule = tier, rule
	}
	return result, o.previewLayers(ctx, wi, result.deferred)
}

// PlanWorkItem plans every layer of the work item that can be planned now, assigns the tier
// and moves the work item to AwaitingApproval. Layers that cannot be planned yet are planned
// at apply time and must then stay inside the create-only envelope. A superseded work item is
// not planned: PlanWorkItem returns it as it is.
func (o *Orchestrator) PlanWorkItem(ctx context.Context, id string) (WorkItem, error) {
	wi, err := o.Get(id)
	if err != nil {
		return WorkItem{}, err
	}
	unlock := o.lockEnv(wi.Env)
	defer unlock()
	// A newer update of the platform code can supersede this one while it waits for the lock.
	if wi, err = o.Get(id); err != nil || wi.State == StateSuperseded {
		return wi, err
	}
	if RunbooksWork(wi) {
		return o.planRunbooks(ctx, wi, false)
	}
	if err := o.pinCommit(&wi); err != nil {
		return wi, o.fail(&wi, "forge", fmt.Errorf("find the commit to plan: %w", err))
	}
	planned, err := o.planLayers(ctx, wi)
	if err != nil {
		if stateErr := o.setState(&wi, StateFailed, failedBy(err), err.Error()); stateErr != nil {
			return WorkItem{}, stateErr
		}
		return wi, err
	}
	return o.endPlan(ctx, wi, planned)
}

// endPlan gives a planned work item its tier. It ends Done when its plans change nothing,
// and waits for approval otherwise. Then an update of the platform code supersedes the
// older updates of its environment.
func (o *Orchestrator) endPlan(ctx context.Context, wi WorkItem, p planned) (WorkItem, error) {
	tier, rule := p.tier, p.rule
	reviewed := p.changes || len(p.deferred) > 0 || p.rules
	if reviewed {
		tier, rule = o.review(ctx, wi, tier, rule)
	}
	wi.Tier, wi.TierRule = tier, rule
	if err := o.setState(&wi, StatePlanned, "orchestrator", "plans saved"); err != nil {
		return WorkItem{}, err
	}
	o.emit(audit.Event{Type: "policy.evaluated", Actor: "policy", Env: wi.Env, WorkItem: wi.ID,
		Summary: fmt.Sprintf("%s is tier %s by rule %s", wi.Title, tier, rule),
		Data:    map[string]any{"tier": tier, "rule": rule, "deferred_layers": p.deferred}})
	var err error
	if !reviewed {
		wi, err = o.endUnchanged(wi)
	} else {
		wi, err = o.requestApproval(ctx, wi, false)
	}
	if err != nil {
		return wi, err
	}
	_, err = o.supersedeOlderUpdates(wi)
	return wi, err
}

// endUnchanged ends a work item whose plans change nothing. The pull request of a release
// merges then: its code changes nothing that runs, and its release is on the branch
// upstream, so no later start proposes it again. Another pull request stays open.
func (o *Orchestrator) endUnchanged(wi WorkItem) (WorkItem, error) {
	if wi.Kind == KindPlatformUpdate && wi.PRID != 0 {
		if err := o.mergePull(wi, fmt.Sprintf("Pull request #%d merged: its plans change "+
			"nothing", wi.PRID)); err != nil {
			return wi, o.setState(&wi, StateFailed, "forge", err.Error())
		}
	}
	err := o.setState(&wi, StateDone, "orchestrator", "the plans change nothing")
	return wi, err
}

// requestApproval writes the explanation of a planned work item and asks for the approvals
// that its tier needs. again is true when a new plan replaced an approved plan. A work item
// whose number of approvers or whose plans cannot be read fails: nobody can approve it, and
// the request must name what the plans destroy.
func (o *Orchestrator) requestApproval(ctx context.Context, wi WorkItem, again bool) (
	WorkItem, error) {
	need, err := o.ApproversRequired(wi.Tier)
	if err != nil {
		return wi, o.setState(&wi, StateFailed, "orchestrator", err.Error())
	}
	plans, err := o.Plans(wi.ID, false)
	if err != nil {
		return wi, o.setState(&wi, StateFailed, "orchestrator", err.Error())
	}
	o.explain(ctx, &wi, plans)
	return o.askApproval(wi, plans, need, again)
}

// askApproval moves a work item with its explanation to AwaitingApproval and records the
// request for the need approvers, with what the plans destroy.
func (o *Orchestrator) askApproval(wi WorkItem, plans []Plan, need int, again bool) (WorkItem,
	error) {
	reason := fmt.Sprintf("tier %s needs %d approvers", wi.Tier, need)
	summary := "Approval needed: " + wi.Title
	if again {
		reason = "the plan changed; earlier approvals do not cover the new plan"
		summary = "Approval needed again: " + wi.Title
	}
	if err := o.setState(&wi, StateAwaitingApproval, "orchestrator", reason); err != nil {
		return WorkItem{}, err
	}
	data := map[string]any{"tier": wi.Tier, "rule": wi.TierRule,
		"sentence": wi.Explanation.Sentence, "approvers_required": need, "title": wi.Title}
	if lines := DestructiveLines(plans); len(lines) > 0 {
		data["destroys"] = lines
	}
	if warnings := o.permissionWarnings(wi.ID); len(warnings) > 0 {
		data["permission_warnings"] = warnings
	}
	o.proposalFacts(wi, data)
	o.emit(audit.Event{Type: "approval.requested", Actor: "orchestrator", Env: wi.Env,
		WorkItem: wi.ID, Summary: summary, Data: data})
	return wi, nil
}

// DestructiveLines returns one line for each resource that the plans destroy or replace, for
// example "destroy aws_db_instance.main in 30-data". The request for approval carries them,
// because the sentence of the request can come from a model.
func DestructiveLines(plans []Plan) []string {
	lines := []string{}
	for _, plan := range plans {
		for _, change := range plan.Facts.Destructive() {
			lines = append(lines, fmt.Sprintf("%s %s in %s", change.Action, change.Address,
				plan.Layer))
		}
	}
	return lines
}

// ReviewRule is the tier rule of a work item whose tier the adversarial review made higher.
const ReviewRule = "adversarial-review"

// review runs the adversarial review of a planned change and returns the tier and the
// rule of the work item. The review can make the tier of the policy engine higher. It can
// never make it lower: a model that is told, or tricked, to call a change safe changes
// nothing. When the review fails, the tier of the policy engine stands and the failure is
// in the audit log.
func (o *Orchestrator) review(ctx context.Context, wi WorkItem, tier, rule string) (string, string) {
	if o.Hooks.Review == nil {
		return tier, rule
	}
	plans, err := o.Plans(wi.ID, false)
	if err != nil {
		plans = nil
	}
	review, err := o.Hooks.Review(ctx, wi, plans, tier)
	if err != nil {
		o.emit(audit.Event{Type: "agent.failed", Actor: "reviewer", Env: wi.Env, WorkItem: wi.ID,
			Summary: "The adversarial review failed; the tier of the policy engine stands",
			Data:    map[string]any{"error": err.Error(), "policy_tier": tier}})
		return tier, rule
	}
	if review.Tier == "" {
		return tier, rule
	}
	final, finalRule := tier, rule
	summary := fmt.Sprintf("Adversarial review agrees with tier %s of the policy engine", tier)
	if review.Tier > tier {
		final, finalRule = review.Tier, ReviewRule
		summary = fmt.Sprintf("Adversarial review raised the tier from %s to %s", tier, final)
	}
	o.emit(audit.Event{Type: "review.completed", Actor: "reviewer", Env: wi.Env, WorkItem: wi.ID,
		Summary: summary, Data: map[string]any{"policy_tier": tier, "policy_rule": rule,
			"proposed_tier": review.Tier, "tier": final, "concerns": review.Concerns,
			"model": review.Source}})
	return final, finalRule
}

func (o *Orchestrator) explain(ctx context.Context, wi *WorkItem, plans []Plan) {
	explanation := TemplateExplanation(*wi, plans)
	if o.Hooks.Explain != nil {
		written, err := o.Hooks.Explain(ctx, *wi, plans)
		if err != nil {
			o.emit(audit.Event{Type: "agent.failed", Actor: "explainer", Env: wi.Env,
				WorkItem: wi.ID, Summary: "Explainer failed; the page shows template text",
				Data: map[string]any{"error": err.Error()}})
		} else {
			explanation = written
		}
	}
	if refusal := o.refusedRollback(*wi); refusal != "" {
		explanation.Rollback = refusal
	}
	wi.Explanation = explanation
	wi.Summary = explanation.Sentence
}

// refusedRollback returns the rollback text of the approval page when the core will not roll
// back the change after a failed verification, or "" when it will. Neither the template nor
// the model reads the release records, so the text comes from the check that the
// verification uses.
func (o *Orchestrator) refusedRollback(wi WorkItem) string {
	if wi.PRID == 0 || wi.RollbackOf != "" {
		return ""
	}
	refusal := o.rollbackRefusal(wi)
	if refusal == "" {
		return ""
	}
	return "No automatic rollback if the verification fails: " + refusal
}

// TemplateExplanation builds the approval text from plan facts alone, without a model.
func TemplateExplanation(wi WorkItem, plans []Plan) Explanation {
	add, change, destroy, outputs := 0, 0, 0, 0
	for _, p := range plans {
		add += p.Facts.Add
		change += p.Facts.Change
		destroy += p.Facts.Destroy + p.Facts.Replace
		outputs += len(p.Facts.Outputs)
	}
	sentence := fmt.Sprintf("%s: %d resources to add, %d to change, %d to destroy or replace "+
		"in %s.", wi.Title, add, change, destroy, strings.Join(wi.Layers, ", "))
	if outputs > 0 {
		sentence += fmt.Sprintf(" %d outputs change.", outputs)
	}
	return Explanation{
		Sentence:     sentence,
		Why:          wi.Trigger,
		Downtime:     "Not estimated",
		UserEffect:   "Not estimated",
		CostChange:   "Not estimated",
		Duration:     "Not estimated",
		PreChecks:    []string{"The plan is saved and its hash is bound to the approval"},
		Backup:       "No backup step is part of this change",
		Rollback:     templateRollback(wi),
		Verification: "Health and version checks after the apply",
		IfDeferred:   "The change stays in the queue. Nothing runs without approval.",
		Source:       "template",
	}
}

// templateRollback says what follows a failed verification, by the rule of verify: the core
// reverts the pull request of a change, and it rolls back neither a rollback nor a work item
// without a pull request.
func templateRollback(wi WorkItem) string {
	switch {
	case wi.RollbackOf != "":
		return "No automatic rollback if the verification fails: the control plane does not " +
			"roll back a rollback. Fix forward"
	case wi.PRID == 0:
		return "No automatic rollback if the verification fails: the work item has no pull " +
			"request to revert. Fix forward"
	}
	return "Revert the pull request and apply the previous commit"
}
