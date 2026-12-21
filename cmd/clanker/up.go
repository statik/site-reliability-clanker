package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	// MapFS is a complete file system in memory. The standard library has no other one.
	"testing/fstest"
	"time"

	"github.com/statik/site-reliability-clanker/internal/agent"
	"github.com/statik/site-reliability-clanker/internal/api"
	"github.com/statik/site-reliability-clanker/internal/applayer"
	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/awsdenial"
	"github.com/statik/site-reliability-clanker/internal/broker"
	"github.com/statik/site-reliability-clanker/internal/detect"
	"github.com/statik/site-reliability-clanker/internal/dispatch"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/gcemetadata"
	"github.com/statik/site-reliability-clanker/internal/localtarget"
	"github.com/statik/site-reliability-clanker/internal/monitor"
	"github.com/statik/site-reliability-clanker/internal/notify"
	"github.com/statik/site-reliability-clanker/internal/ollama"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/packinputs"
	"github.com/statik/site-reliability-clanker/internal/policy"
	"github.com/statik/site-reliability-clanker/internal/release"
	"github.com/statik/site-reliability-clanker/internal/runbook"
	"github.com/statik/site-reliability-clanker/internal/runner"
	"github.com/statik/site-reliability-clanker/internal/scrub"
	"github.com/statik/site-reliability-clanker/internal/sim"
	"github.com/statik/site-reliability-clanker/internal/sink"
	"github.com/statik/site-reliability-clanker/internal/store"
)

const (
	mailpitImage     = "axllent/mailpit:v1.33.1"
	mailpitContainer = "clanker-mailpit"
	demoAdminToken   = "local-demo-token"
)

func runSink(ctx context.Context, addr string) error {
	server := &http.Server{Addr: addr, Handler: (&sink.Sink{}).Handler(),
		ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			slog.Error("stop webhook sink", "error", err)
		}
	}()
	slog.Info("webhook sink listens", "url", "http://"+addr)
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("webhook sink on %s: %w", addr, err)
	}
	return nil
}

// ensureMailpit starts the local mail catcher when nothing listens on the SMTP port.
func ensureMailpit(smtpAddr string) error {
	if conn, err := net.DialTimeout("tcp", smtpAddr, time.Second); err == nil {
		conn.Close()
		return nil
	}
	if err := exec.Command("docker", "start", mailpitContainer).Run(); err == nil {
		return nil
	}
	out, err := exec.Command("docker", "run", "-d", "--name", mailpitContainer,
		"-p", "127.0.0.1:8025:8025", "-p", "127.0.0.1:1025:1025", mailpitImage).CombinedOutput()
	if err != nil {
		return fmt.Errorf("start Mailpit for local email: %w: %s", err,
			strings.TrimSpace(string(out)))
	}
	return nil
}

var demoUsers = []orchestrator.User{
	{Name: "alice", Display: "Alice Ng", Role: "approver", Email: "alice@example.com"},
	{Name: "bob", Display: "Bob Okafor", Role: "approver", Email: "bob@example.com"},
	{Name: "carol", Display: "Carol Reyes", Role: "admin", Email: "carol@example.com"},
	{Name: "dave", Display: "Dave Lindqvist", Role: "viewer", Email: "dave@example.com"},
}

// demoApprover is the demo user whose place the person who ran the wizard takes.
const demoApprover = "alice"

// localUsers returns the users of a control plane with no sign-in: the demo users, or,
// when the wizard gave the name of a person, that person in the place of the first
// demo approver.
func localUsers(operator string) []orchestrator.User {
	if operator == "" {
		return demoUsers
	}
	name := operatorUserName(operator)
	users := []orchestrator.User{{Name: name, Display: operator, Role: "approver",
		Email: name + "@example.com", SelfDeclared: true}}
	for _, u := range demoUsers {
		if u.Name != demoApprover {
			users = append(users, u)
		}
	}
	return users
}

// operatorUserName makes the short name of a user from the name of a person: the
// ASCII letters and digits of the first word that has one, in lower case. The
// dashboard sends this name in a header, which carries only ASCII. A name that a
// demo user keeps gets a digit, so the two stay different users.
func operatorUserName(operator string) string {
	name := "operator"
	for _, word := range strings.Fields(strings.ToLower(operator)) {
		letters := strings.Map(asciiLetterOrDigit, word)
		if letters != "" {
			name = letters
			break
		}
	}
	for _, u := range demoUsers {
		if u.Name == name && u.Name != demoApprover {
			return name + "1"
		}
	}
	return name
}

func asciiLetterOrDigit(r rune) rune {
	if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
		return r
	}
	return -1
}

func seedUsers(db *sql.DB, users []orchestrator.User) error {
	for _, u := range users {
		if _, err := db.Exec(`INSERT INTO users (name, display, role, email, self_declared)
			VALUES ($1,$2,$3,$4,$5) ON CONFLICT (name) DO NOTHING`, u.Name, u.Display, u.Role,
			u.Email, u.SelfDeclared); err != nil {
			return fmt.Errorf("seed user %s: %w", u.Name, err)
		}
	}
	return nil
}

// platformRelease returns the release tree of the platform repository: the platform code
// of the source files, and the deploy files of each installed pack below the directory of
// that pack, apps/<name>/, where the stacks read them. The files of the layers that come
// from the manifests of the packs (app-<name>.tf, the lines of the packs in the tfvars
// files, moved.tf of 40-platform) replace those of the source files. The first start seeds
// the repository with this tree, and each start compares it with the tree of the release
// that the core imported last.
func platformRelease(source fs.FS, packs []applayer.Installed) (map[string]fs.FS, error) {
	platform, err := fs.Sub(source, "platform")
	if err != nil {
		return nil, fmt.Errorf("open platform of the source files: %w", err)
	}
	files := map[string]fs.FS{}
	for _, p := range packs {
		deploy, err := p.Pack.PlatformFiles()
		if err != nil {
			return nil, fmt.Errorf("open the deploy files of the application pack %s: %w",
				p.Pack.Name, err)
		}
		maps.Copy(files, deploy)
	}
	if files["platform"], err = applayer.Platform(packs, platform); err != nil {
		return nil, fmt.Errorf("write the layers of the packs: %w", err)
	}
	return files, nil
}

// seedForge makes the repositories of the forge from the source files, when they do not
// exist yet. The platform repository gets the release tree of platformRelease and the
// branch upstream, which holds the release tree of the last import. The settings file of
// the approvals replaces policy/approvals.json of the source files, when the start sets
// one. Each pack gets its releases repository.
func seedForge(f *forge.Forge, source fs.FS, packs []applayer.Installed,
	approvals approvalSeed) error {
	platform, err := platformRelease(source, packs)
	if err != nil {
		return err
	}
	message := "Seed platform code and the deploy files of " + strings.Join(titles(packs), ", ")
	if err := f.SeedRelease(orchestrator.PlatformRepo, platform, message); err != nil {
		return err
	}
	if err := seedRunbooks(f, source, manifests(packs), approvals); err != nil {
		return err
	}
	warnAboutApprovals(f, approvals)
	for _, p := range packs {
		release, err := firstRelease(p.Pack)
		if err != nil {
			return err
		}
		if err := f.Seed(p.Pack.Releases.Repository, release,
			"Release "+p.Pack.Releases.First); err != nil {
			return err
		}
	}
	return nil
}

// titles returns the titles of the packs.
func titles(packs []applayer.Installed) []string {
	out := []string{}
	for _, p := range packs {
		out = append(out, p.Pack.Title)
	}
	return out
}

// runbooksRelease returns the release tree of the runbooks repository: the policies and the
// notification routes of the source files, with the settings file of the approvals when the
// start sets one, and the runbooks of each pack in jobs/<pack>/. A pack can put files only
// there, so it cannot bring a policy or a notification route. The first start seeds the
// repository with this tree, and each start compares it with the tree of the release that
// the core imported last.
func runbooksRelease(source fs.FS, packs []pack.Pack, approvals approvalSeed) (
	map[string]fs.FS, error) {
	tree, err := fs.Sub(source, "runbooks")
	if err != nil {
		return nil, fmt.Errorf("open runbooks of the source files: %w", err)
	}
	if approvals.file != nil {
		if tree, err = withFile(tree, policy.ApprovalsPath, approvals.file); err != nil {
			return nil, err
		}
	}
	runbooks := map[string]fs.FS{".": tree}
	for _, app := range packs {
		jobs, err := app.RunbookFiles()
		if err != nil {
			return nil, fmt.Errorf("open the runbooks of the application pack %s: %w",
				app.Name, err)
		}
		if jobs != nil {
			runbooks[path.Join(orchestrator.RunbookJobsDir, app.Name)] = jobs
		}
	}
	return runbooks, nil
}

// seedRunbooks makes the runbooks repository from its release tree, with the branch
// upstream at its first commit. It does nothing when the repository exists.
func seedRunbooks(f *forge.Forge, source fs.FS, packs []pack.Pack,
	approvals approvalSeed) error {
	runbooks, err := runbooksRelease(source, packs, approvals)
	if err != nil {
		return err
	}
	return f.SeedRelease(orchestrator.RunbooksRepo, runbooks,
		"Seed runbooks, policies and notification routes")
}

// firstRelease returns the content of the releases repository of the application at the
// first start: the note of the first release only, and the main chart when the pack has
// one. The simulator publishes the later releases.
func firstRelease(app pack.Pack) (map[string]fs.FS, error) {
	first := app.Releases.First
	note, err := app.ReadReleaseNote(first)
	if err != nil {
		return nil, fmt.Errorf("read the %s release note of %s: %w", first, app.Name, err)
	}
	release := map[string]fs.FS{app.Releases.Directory: fstest.MapFS{
		first + ".md": {Data: note, Mode: 0o644}}}
	if app.Deploy.Chart != "" {
		if release[app.Deploy.Chart], err = app.ChartFiles(); err != nil {
			return nil, fmt.Errorf("open the chart of the application pack %s: %w", app.Name,
				err)
		}
	}
	return release, nil
}

// adapters returns the channels of the notifier. It also builds the chat apps, which are
// the adapters of their platforms.
func adapters(c *components, o options) ([]notify.Adapter, error) {
	var err error
	if c.chat, err = buildChat(c, o); err != nil {
		return nil, err
	}
	where := channelTargets(o.cloud, o.sinkAddr, os.Getenv)
	if o.demo && where.email != "" {
		if err := ensureMailpit(where.email); err != nil {
			return nil, err
		}
	}
	return channelAdapters(c, where), nil
}

// channelAdapters builds the channels of the notifier for the targets: the email, the Slack
// app and the Teams adapter of the chat apps, and Discord.
func channelAdapters(c *components, where targets) []notify.Adapter {
	var teams notify.Adapter
	if where.teams != "" {
		teams = notify.Teams{WebhookURL: where.teams}
	}
	slack, teams := c.chat.adapters(teams)
	channels := []notify.Adapter{}
	if where.email != "" {
		channels = append(channels, notify.Email{Addr: where.email, From: "clanker@example.com",
			Recipients: emailRecipients(c.db)})
	}
	for _, adapter := range []notify.Adapter{slack, teams} {
		if adapter != nil {
			channels = append(channels, adapter)
		}
	}
	if where.discord != "" {
		channels = append(channels, notify.Discord{WebhookURL: where.discord})
	}
	return channels
}

// emailRecipients returns the function that reads the email addresses of an audience from
// the users table: the approvers, the admins, or both.
func emailRecipients(db *sql.DB) func(audience string) []string {
	return func(audience string) []string {
		role := map[string]string{"approvers": "approver", "admins": "admin"}[audience]
		query := `SELECT email FROM users WHERE role IN ('approver', 'admin')`
		args := []any{}
		if role != "" {
			query, args = `SELECT email FROM users WHERE role = $1`, []any{role}
		}
		rows, err := db.Query(query, args...)
		if err != nil {
			return nil
		}
		defer rows.Close()
		emails := []string{}
		for rows.Next() {
			var email string
			if err := rows.Scan(&email); err == nil {
				emails = append(emails, email)
			}
		}
		return emails
	}
}

// targets are where the channels of the notifier send: the SMTP address of the email and
// the webhooks of Teams and Discord. An empty target means that the channel does not exist.
// Slack has no target: only the Slack app sends there.
type targets struct{ email, teams, discord string }

// channelTargets reads the targets of the channels. On the local target a channel with no
// setting sends to Mailpit or to the webhook sink on this machine. On a cloud nothing
// listens there, so a channel with no setting does not exist.
func channelTargets(cloud, sinkAddr string, getenv func(string) string) targets {
	where := targets{email: getenv("CLANKER_SMTP_ADDR"), teams: getenv("CLANKER_TEAMS_WEBHOOK"),
		discord: getenv("CLANKER_DISCORD_WEBHOOK")}
	if cloud != "local" {
		return where
	}
	sinkURL := "http://" + sinkAddr
	for _, fill := range []struct {
		target   *string
		fallback string
	}{{&where.email, "127.0.0.1:1025"}, {&where.teams, sinkURL + "/teams"},
		{&where.discord, sinkURL + "/discord"}} {
		if *fill.target == "" {
			*fill.target = fill.fallback
		}
	}
	return where
}

// linkBase returns the start of the links in notifications: the public URL of the
// dashboard that people open, or, on a machine without one, the listen address.
func linkBase(addr string, getenv func(string) string) string {
	if public := strings.TrimRight(getenv(publicURLEnv), "/"); public != "" {
		return public
	}
	return "http://" + addr
}

// components holds everything that `up` starts on one session of the writer lock.
type components struct {
	// writer is the hold on the database. Only one control plane has it at a time. db is the
	// database of writer: its session runs every statement of the control plane.
	writer *store.Writer
	db     *sql.DB
	// cancel ends the work of the control plane.
	cancel context.CancelFunc
	clock  *sim.Clock
	log    *audit.Log
	forge  *forge.Forge
	// runner reads the files of the runner directory. Only the local target uses it, for
	// the administrator kubeconfig and the image registry.
	runner     *runner.Runner
	dispatcher *dispatch.Dispatcher
	broker     *broker.Broker
	orch       *orchestrator.Orchestrator
	monitor    *monitor.Monitor
	notifier   *notify.Notifier
	agent      *agent.Agent
	detector   *detect.Detector
	sim        *sim.Simulator
	// packs are the installed packs of the environment, in the order of their installation.
	packs []applayer.Installed
	// chat is the apps for approval in Slack and Teams. Nil when none is configured.
	chat *chatApps
	// localModel starts and stops the model server on this machine. Only the local
	// target has it.
	localModel *ollama.Control
	// generated makes the value of a generated input of a pack from the signing key of the
	// broker (internal/packinputs).
	generated func(name, input string) (string, error)
	// approvals is the number of approvers of tier T3 that this start sets, which the
	// release tree of the runbooks repository has.
	approvals approvalSeed
}

// target holds the parts that only one kind of target has. On a cloud manualChange is nil:
// the drift scene reports that it cannot run. On AWS the issuer is nil without the outputs
// of layer 00-bootstrap: the broker then exchanges no grant.
type target struct {
	issuer       broker.Issuer
	manualChange func(context.Context, string) error
}

// localTarget makes the data directory and the parts of the local target, which all use
// files of that directory and start programs.
func localTarget(c *components, o options) (target, error) {
	if err := os.MkdirAll(o.dataDir, 0o755); err != nil {
		return target{}, fmt.Errorf("create data directory %s: %w", o.dataDir, err)
	}
	var err error
	if c.runner, err = runner.New(o.dataDir); err != nil {
		return target{}, err
	}
	adminKubeconfig := func(env string) (string, error) {
		path := filepath.Join(c.runner.StateDir(env), "kubeconfig")
		if _, err := os.Stat(path); err != nil {
			return "", fmt.Errorf("environment %s has no cluster yet: apply layer 20-cluster "+
				"first", env)
		}
		return path, nil
	}
	// The targets are known after the first apply of the layer of the platform.
	targets := func(env string) ([]pack.Targets, bool) {
		outputs, err := store.LayerOutputs(c.db, env, pack.TargetsLayer)
		if err != nil {
			return nil, false
		}
		found, err := pack.ParseAllTargets(outputs)
		if err != nil {
			return nil, false
		}
		return slices.Collect(maps.Values(found)), true
	}
	return target{issuer: localtarget.Credentials{AdminKubeconfig: adminKubeconfig,
		Targets: targets},
		manualChange: localtarget.ManualChange(adminKubeconfig, targets)}, nil
}

// machineModel returns the control of the model server on this machine. Only the local
// target has one: on a cloud the core starts no program.
func machineModel(o options) *ollama.Control {
	if o.cloud != "local" {
		return nil
	}
	return localModelControl(os.Getenv, o.dataDir)
}

// build takes the writer lock of the database and makes the parts of the control plane.
// While it waits for the lock, gate says why. model is the control of the model server on
// this machine, or nil.
func build(ctx context.Context, o options, gate *startGate, model *ollama.Control) (
	_ *components, err error) {
	approvals, err := startSettings(o)
	if err != nil {
		return nil, err
	}
	c := &components{localModel: model}
	var on target
	if o.cloud == "local" {
		if on, err = localTarget(c, o); err != nil {
			return nil, err
		}
	}
	secret, err := loadSecrets(o)
	if err != nil {
		return nil, err
	}
	registerSecrets(secret, os.Getenv)
	if c.writer, err = holdWriter(ctx, secret.databaseURL, gate); err != nil {
		return nil, err
	}
	c.db = c.writer.DB()
	defer c.releaseOnError(&err)
	if err := buildPipeline(ctx, c, o, &on, secret); err != nil {
		return nil, err
	}
	c.orch.Catalog = o.catalogPacks()
	if c.orch.PlatformSource, err = fs.Sub(o.source, "platform"); err != nil {
		return nil, fmt.Errorf("open platform of the source files: %w", err)
	}
	if c.packs, err = environmentPacks(c.orch, o); err != nil {
		return nil, err
	}
	c.orch.App = c.packs[0].Pack
	if err := givePackInputs(c, o, secret.signingKey); err != nil {
		return nil, err
	}
	c.generated = func(name, input string) (string, error) {
		return packinputs.Generated(secret.signingKey, name, input)
	}
	giveHostInputs(c.orch, o, secret.signingKey)
	if err := claimHealth(c.db, o.env, c.orch.App.Name); err != nil {
		return nil, err
	}
	if err := buildWatchers(ctx, c, o, on, approvals); err != nil {
		return nil, err
	}
	return c, nil
}

// startSettings checks the settings that stop a start before anything starts: the number of
// approvers, and the inputs of the pack, such as a licence, without which its application
// does not run.
func startSettings(o options) (approvalSeed, error) {
	approvals, err := approvalsSetting(o.t3Approvers, os.Getenv)
	if err != nil {
		return approvalSeed{}, err
	}
	for _, name := range o.starting {
		if _, err := packinputs.Given(o.catalogPack(name).pack, os.Getenv); err != nil {
			return approvalSeed{}, err
		}
	}
	return approvals, nil
}

// releaseOnError ends the session of the writer lock when *err is not nil: a start that
// failed after it took the lock. The next core must not wait for this one during the wait of
// --exit-delay, nor for a session that the end of the program leaves open: the instance can
// power off without closing it.
func (c *components) releaseOnError(err *error) {
	if *err == nil {
		return
	}
	if closeErr := c.writer.Close(); closeErr != nil {
		slog.Error("give the writer lock back after a failed start", "error", closeErr)
	}
}

// envConfig returns the environment of the control plane. On AWS and Google Cloud it reads
// the outputs of layer 00-bootstrap, which give the broker its issuer. On AWS it also reads
// the variables of the layers. On Google Cloud an environment without the settings of its
// runners has no runner, so each step that needs one fails with the reason.
func envConfig(ctx context.Context, c *components, o options, on *target) (
	orchestrator.EnvConfig, error) {
	env := orchestrator.EnvConfig{Name: o.env, Cloud: o.cloud}
	var err error
	switch o.cloud {
	case "gcp":
		env, on.issuer, err = gcpEnvironment(ctx, c, env, o.gcp)
		return env, err
	case "aws":
		if env, on.issuer, err = awsEnvironment(c, env, o.aws.sts); err != nil {
			return env, err
		}
		env.Variables, err = layerVariables(o.source, o.cloud, os.Getenv)
		return env, err
	}
	return env, nil
}

// buildPipeline opens the database and makes the parts that carry a change: the clock, the
// audit log, the forge, the dispatcher of the runners, the broker and the orchestrator.
func buildPipeline(ctx context.Context, c *components, o options, on *target,
	secret secrets) error {
	var err error
	if c.clock, err = sim.NewClock(c.db); err != nil {
		return err
	}
	c.log = audit.New(c.db, c.clock)
	c.forge = forge.New(c.db)
	env, err := envConfig(ctx, c, o, on)
	if err != nil {
		return err
	}
	if c.dispatcher, err = newDispatcher(ctx, o); err != nil {
		return err
	}
	c.dispatcher.Refused = recordRefusal(c.log)
	c.broker, err = broker.New(c.db, c.clock, secret.signingKey, on.issuer,
		func() (policy.Approvals, error) { return orchestrator.ApprovalSettings(c.forge) })
	if err != nil {
		return err
	}
	c.orch = &orchestrator.Orchestrator{DB: c.db, Audit: c.log, Forge: c.forge,
		Runners: c.dispatcher, Broker: c.broker, Clock: c.clock, DataDir: o.dataDir,
		Envs: map[string]orchestrator.EnvConfig{o.env: env}}
	if o.demo {
		c.orch.JobVariables = map[string]string{"TF_VAR_admin_token": demoAdminToken}
		scrub.Add(demoAdminToken)
	}
	return addCollectorVariables(c.orch, o.cloud, o.addr, o.env, os.Getenv)
}

// buildWatchers seeds the forge and makes the parts that watch and report: the monitor,
// the notifier, the agent, the detector and the simulator.
func buildWatchers(ctx context.Context, c *components, o options, on target,
	approvals approvalSeed) error {
	c.monitor = monitor.New(c.db, c.clock)
	// Until each part of the core reads every pack, the parts that read one read the first.
	first := c.packs[0].Pack
	c.monitor.App = first
	c.monitor.Packs = func(env string) ([]pack.Pack, error) {
		placed, err := c.orch.Packs(env)
		return manifests(placed), err
	}
	// The demo users have no way to sign in. They exist only for the user switcher.
	if o.demo {
		if err := seedUsers(c.db, localUsers(o.operator)); err != nil {
			return err
		}
	}
	if err := seedForge(c.forge, o.source, c.packs, approvals); err != nil {
		return err
	}
	if err := prepareRunbooks(c.orch, first.Name); err != nil {
		return err
	}
	c.approvals = approvals
	channelAdapters, err := adapters(c, o)
	if err != nil {
		return err
	}
	c.notifier = notify.New(c.db, c.log, c.clock, linkBase(o.addr, os.Getenv), channelAdapters,
		func() (notify.Rules, error) {
			raw, err := c.forge.ReadFile(orchestrator.RunbooksRepo, "main",
				"notifications/routes.json")
			if err != nil {
				return notify.Rules{}, err
			}
			return notify.ParseRules([]byte(raw))
		})
	llm, models, err := chooseLLM(os.Getenv, bedrockFor(ctx, o), gceToken(gcemetadata.New()))
	if err != nil {
		return err
	}
	c.agent = &agent.Agent{DB: c.db, Audit: c.log, Orch: c.orch, Forge: c.forge,
		Monitor: c.monitor, Clock: c.clock, LLM: llm, Models: models,
		DailyBudgetUSD: 5, DailyBudgetTokens: agent.DefaultDailyTokens, App: first}
	c.detector = &detect.Detector{DB: c.db, Audit: c.log, Orch: c.orch, Forge: c.forge,
		Monitor: c.monitor, Clock: c.clock, OnFinding: c.agent.HandleFinding, App: first,
		Packs: c.monitor.Packs, Trail: trailHook(o, c.orch.Envs[o.env].Region, c.clock.Offset)}
	c.sim = &sim.Simulator{DB: c.db, Clock: c.clock, Audit: c.log, Forge: c.forge,
		Detector: c.detector, Orch: c.orch, Monitor: c.monitor, Notifier: c.notifier,
		AdminToken: demoAdminToken, ManualChange: on.manualChange,
		Env: o.env, App: first}
	c.orch.Hooks = orchestratorHooks(c, o)
	return nil
}

// prepareRunbooks brings a runbooks repository from before this core to the layout and the
// branches that its updates need. Its runbooks move from jobs/ to jobs/<first pack>/ when it
// is from before several packs (docs/PACKS.md C.9). Then it gets the branch upstream at the
// head of main when it has none, before a person can push: until now only the core wrote to
// its main.
func prepareRunbooks(orch *orchestrator.Orchestrator, first string) error {
	if err := orch.MigrateRunbooks(first); err != nil {
		return err
	}
	return orch.StartRunbooksUpstream()
}

// orchestratorHooks connects the agent, the monitor and the image build to the pipeline.
func orchestratorHooks(c *components, o options) orchestrator.Hooks {
	return orchestrator.Hooks{Explain: c.agent.Explain, Review: c.agent.Review,
		Verify: c.monitor.Verify,
		LayerApplied: func(ctx context.Context, wi orchestrator.WorkItem, layer string) error {
			if !o.demo || o.cloud != "local" {
				return nil
			}
			switch {
			case layer == "10-network":
				return publishImages(ctx, c, o, nil)
			case wi.Kind == orchestrator.KindPackAdd && layer == pack.TargetsLayer:
				return publishImages(ctx, c, o, wi.Packs)
			}
			return nil
		},
		Applied: func(ctx context.Context, wi orchestrator.WorkItem) {
			if _, err := c.monitor.TakeSnapshot(ctx, wi.Env, "after "+wi.ID); err != nil {
				slog.Error("take snapshot", "work_item", wi.ID, "error", err)
			}
		},
		Denials:      denialsHook(o, c.orch.Envs[o.env].Region),
		PacksChanged: func(_ context.Context, env string) error { return packsChanged(c, o, env) },
		Rehearse:     rehearseHook(c.db, o)}
}

// packsChanged follows a change of the packs of the environment: each pack gets its
// releases repository, and the branch upstream of the platform repository and of the
// runbooks repository gets the release tree with the packs, so that the next release merges
// into their files without a conflict (docs/PACKS.md C.8).
func packsChanged(c *components, o options, env string) error {
	packs, err := c.orch.Packs(env)
	if err != nil {
		return err
	}
	for _, p := range packs {
		release, err := firstRelease(p.Pack)
		if err != nil {
			return err
		}
		if err := c.forge.Seed(p.Pack.Releases.Repository, release,
			"Release "+p.Pack.Releases.First); err != nil {
			return err
		}
	}
	tree, err := platformRelease(o.source, packs)
	if err != nil {
		return err
	}
	if err := c.forge.RecordRelease(orchestrator.PlatformRepo, tree, version); err != nil {
		return err
	}
	runbooks, err := runbooksRelease(o.source, manifests(packs), c.approvals)
	if err != nil {
		return err
	}
	return c.forge.RecordRelease(orchestrator.RunbooksRepo, runbooks, version)
}

// denialsHook explains the access denials of AWS in the output of a failed job with the
// role of the core, in the region of the environment by default. The local target has none.
func denialsHook(o options, region string) func(context.Context, string) []string {
	if o.cloud != "aws" {
		return nil
	}
	return awsdenial.Decoder{Toolbox: o.aws.toolbox, STS: o.aws.decode, Region: region,
		Caller: "the role of the core"}.Explain
}

// publishImages builds the releases of each installed pack that has a build program, or of
// the packs that names gives, and pushes them to the registry of the local target. It stands
// in for the release pipeline of the application, which the prototype does not have. It
// runs when the registry exists, before the application layer needs it. A pack with no
// build program has its images in a registry already.
func publishImages(ctx context.Context, c *components, o options, names []string) error {
	outputs, err := store.LayerOutputs(c.db, o.env, "10-network")
	if err != nil {
		return err
	}
	registry, _ := outputs["image_registry"].(string)
	if registry == "" {
		return fmt.Errorf("layer 10-network of %s has no image_registry output", o.env)
	}
	if names == nil {
		packs, err := c.orch.Packs(o.env)
		if err != nil {
			return err
		}
		for _, p := range packs {
			names = append(names, p.Pack.Name)
		}
	}
	for _, name := range names {
		entry := o.catalogPack(name)
		if entry.pack.Deploy.Build == "" {
			continue
		}
		if err := buildImages(ctx, c, o, entry, registry); err != nil {
			return err
		}
	}
	return nil
}

// buildImages runs the build program of one pack with the registry.
func buildImages(ctx context.Context, c *components, o options, entry catalogPack,
	registry string) error {
	app := entry.pack
	logPath := filepath.Join(o.dataDir, "logs", "image-build-"+app.Name+".log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return fmt.Errorf("create log directory: %w", err)
	}
	logFile, err := os.Create(logPath)
	if err != nil {
		return fmt.Errorf("create image build log: %w", err)
	}
	defer logFile.Close()
	build := filepath.Join(entry.disk, filepath.FromSlash(app.Deploy.Build))
	cmd := exec.CommandContext(ctx, build, registry)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("build and push the %s images to %s: %w; see %s", app.Title,
			registry, err, logPath)
	}
	_, err = c.log.Append(audit.Event{Type: "sim.images_published", Actor: "simulator",
		Env:     o.env,
		Summary: app.Title + " images for all releases are in the registry " + registry,
		Data:    map[string]any{"registry": registry, "pack": app.Name}})
	return err
}

// signDemoApprovals signs, as the demo admin, a standing approval for each runbook of the
// runbooks repository that a standing approval can cover.
func signDemoApprovals(orch *orchestrator.Orchestrator) error {
	definitions, err := orch.Runbooks()
	if err != nil {
		return err
	}
	for _, definition := range definitions {
		if definition.Tier != runbook.StandingTier {
			continue
		}
		if err := orch.SignStandingApproval(definition.Pack, definition.Name,
			"carol"); err != nil {
			return err
		}
	}
	return nil
}

// firstRun signs the demo standing approvals and opens and plans the blank-slate work item
// when the control plane has no work item yet.
func firstRun(ctx context.Context, c *components, o options) error {
	wi, proposed, err := proposeFirstDeployment(c, o)
	if err != nil || !proposed {
		return err
	}
	go func() {
		if _, err := c.orch.PlanWorkItem(context.WithoutCancel(ctx), wi.ID); err != nil {
			slog.Error("plan the blank-slate work item", "error", err)
		}
	}()
	return nil
}

// proposeFirstDeployment signs the demo standing approvals and opens the blank-slate work
// item when the control plane has no work item yet. It reports whether it opened one. In an
// environment where only the changes that people push run plans, it opens none.
func proposeFirstDeployment(c *components, o options) (orchestrator.WorkItem, bool, error) {
	items, err := c.orch.List()
	if err != nil || len(items) > 0 {
		return orchestrator.WorkItem{}, false, err
	}
	if o.demo {
		if err := signDemoApprovals(c.orch); err != nil {
			return orchestrator.WorkItem{}, false, err
		}
	}
	env := c.orch.Envs[o.env]
	if env.OnlyPushedChanges() {
		slog.Info("the control plane proposes no blank-slate deployment: only the changes "+
			"that people push run plans on this cloud for now (#388)", "cloud", env.Cloud,
			"env", o.env)
		return orchestrator.WorkItem{}, false, nil
	}
	wi, err := c.orch.Create(orchestrator.NewWorkItem{
		Title: "Blank-slate deployment of " + o.env, Kind: orchestrator.KindBlankSlate, Env: o.env,
		Layers:  env.BlankSlateLayers(),
		Trigger: "First run: no layer of this environment exists",
		Actor:   "orchestrator"})
	return wi, err == nil, err
}

// standbyReason says why the control plane cannot plan the layers of its environment, or
// is empty when it can: on the local target; on AWS when the broker has an issuer of STS
// sessions, the dispatcher has a launcher of runner tasks, and the environment has a state
// backend; and on Google Cloud when the environment has a runner, which both settings of
// the runners give.
func standbyReason(cloud string, env orchestrator.EnvConfig, hasIssuer bool,
	launcher dispatch.Launcher) string {
	switch cloud {
	case "local":
		return ""
	case "gcp":
		return env.NoRunner
	case "aws":
		missing := []string{}
		if !hasIssuer || len(env.Backend) == 0 {
			missing = append(missing, bootstrapEnv)
		}
		if _, none := launcher.(noLauncher); none {
			missing = append(missing, awsRunnerEnv)
		}
		if len(missing) == 0 {
			return ""
		}
		return "set " + strings.Join(missing, " and ")
	default:
		return "the control plane cannot plan a layer on " + cloud + " yet"
	}
}

// startWork starts the monitor, the detector, the update of the platform code to this
// release and the first deployment of the environment when the control plane can plan its
// layers. Otherwise the control plane serves the dashboard, proposes no deployment and
// logs why. The update of the platform code runs before the first deployment, so that a
// first deployment plans the platform code of this release.
func startWork(ctx context.Context, c *components, o options) error {
	reason := standbyReason(o.cloud, c.orch.Envs[o.env], c.broker.HasIssuer(),
		c.dispatcher.Launcher)
	if reason != "" {
		slog.Warn("the control plane stands by: it plans no layer and proposes no deployment",
			"cloud", o.cloud, "env", o.env, "reason", reason)
		return nil
	}
	go c.monitor.Run(ctx, []string{o.env}, 10*time.Second)
	go c.detector.Run(ctx, []string{o.env}, 20*time.Second)
	if c.detector.Trail != nil {
		go c.detector.RunTrails(ctx, time.Minute)
	}
	updatePlatformCode(ctx, c, o)
	applyNewInputs(ctx, c, o)
	return firstRun(ctx, c, o)
}

// applyNewInputs opens and plans the work item that applies the inputs of the packs, such as
// a licence, when the settings of this start have other values than the last apply of
// 40-platform wrote (docs/PACKS.md D.4). It first gives the host packs the inputs that the
// settings have for them (E.12).
func applyNewInputs(ctx context.Context, c *components, o options) {
	if err := c.orch.GiveHostSettings(ctx, o.env); err != nil {
		slog.Error("give the host packs the inputs of the settings", "error", err)
	}
	wi, found, err := c.orch.ApplyNewInputs(o.env)
	if err != nil {
		slog.Error("compare the inputs of the packs with the last apply", "error", err)
		return
	}
	if !found {
		return
	}
	slog.Info("the inputs of packs changed; a work item applies them", "work_item", wi.ID,
		"packs", wi.Packs)
	go func() {
		if _, err := c.orch.PlanWorkItem(context.WithoutCancel(ctx), wi.ID); err != nil {
			slog.Error("plan the work item of the new inputs", "work_item", wi.ID,
				"error", err)
		}
	}()
}

func schedulerLoop(ctx context.Context, c *components) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := c.orch.RunDue(); err != nil {
				slog.Error("start scheduled work", "error", err)
			}
			expired, err := c.broker.ExpireOverdue()
			if err != nil {
				slog.Error("expire grants", "error", err)
			}
			for _, g := range expired {
				if _, err := c.log.Append(audit.Event{Type: "grant.expired", Actor: "broker",
					Env: g.Env, Layer: g.Layer, WorkItem: g.WorkItem,
					Summary: fmt.Sprintf("Grant %s expired", g.ID),
					Data:    map[string]any{"grant": g.ID}}); err != nil {
					slog.Error("record grant expiry", "error", err)
				}
			}
		}
	}
}

// reconcile ends the work that the last stop of the control plane interrupted, plans again
// what was not yet in the apply, moves the incidents that ended Failed before an incident
// waited for a person to NeedsHuman, and marks the failed work items that later work
// superseded.
func reconcile(ctx context.Context, c *components) error {
	ended, err := c.orch.Reconcile(ctx)
	if err != nil {
		return err
	}
	if ended.Jobs+ended.Grants+len(ended.Failed)+len(ended.Replan)+len(ended.NeedsHuman) > 0 {
		slog.Warn("ended the work that the last stop interrupted", "jobs", ended.Jobs,
			"grants", ended.Grants, "failed", strings.Join(ended.Failed, ","),
			"planned_again", strings.Join(ended.Replan, ","),
			"incidents_for_a_person", strings.Join(ended.NeedsHuman, ","))
	}
	moved, err := c.orch.MoveFailedIncidents()
	if err != nil {
		return err
	}
	if len(moved) > 0 {
		slog.Info("failed incidents now need a human", "incidents", strings.Join(moved, ","))
	}
	superseded, err := c.orch.SupersedeFailures()
	if err != nil {
		return err
	}
	if len(superseded) > 0 {
		slog.Info("later work superseded failed work items", "work_items",
			strings.Join(superseded, ","))
	}
	// The plans run one after the other, as they did before the stop.
	go func() {
		for _, id := range ended.Replan {
			if _, err := c.orch.PlanWorkItem(context.WithoutCancel(ctx), id); err != nil {
				slog.Error("plan a work item again after a restart", "work_item", id, "error", err)
			}
		}
	}()
	return nil
}

// stopModelServer stops the model server that this control plane started. After a
// restart the control plane does not know that it started one, so the server must not
// stay.
func stopModelServer(control *ollama.Control) {
	if control == nil || control.Server == nil {
		return
	}
	if err := control.Server.Stop(); err != nil {
		slog.Error("stop the model server", "error", err)
	}
}

// up starts the control plane and serves it until ctx ends. It listens from its start:
// until the control plane is ready, each request gets HTTP 503 with the reason. When the
// session of the writer lock ends, such as at a restart or a failover of the database, it
// stops the work of the control plane and starts it again on a new session (see restart),
// without a restart of the program. On a stop, such as a SIGTERM, it ends its session of the
// writer lock before it returns.
func up(ctx context.Context, o options) error {
	gate := newStartGate()
	front, err := listen(o.addr, gate)
	if err != nil {
		return err
	}
	return runControlPlane(ctx, o, front, gate)
}

// runControlPlane starts the control plane behind front, whose gate answers each request
// with the reason until the control plane is ready, and serves it until ctx ends, as up
// describes. It stops front. The core on Google Cloud listens before it reads its settings,
// so it gives its own front.
func runControlPlane(ctx context.Context, o options, front *httpFront, gate *startGate) error {
	model := machineModel(o)
	defer stopModelServer(model)
	if o.demo {
		go serveSink(ctx, o.sinkAddr)
	}
	c, err := start(ctx, o, gate, model, time.Time{})
	if errors.Is(err, store.ErrWaitEnded) {
		slog.Warn("the database connection broke while this control plane waited for the "+
			"writer lock: it connects again", "error", err)
		c, err = restart(ctx, o, gate, model, time.Time{}), nil
	}
	for c != nil {
		lost, serveErr := front.serve(ctx, c.writer.Lost())
		if !lost {
			err = serveErr
			break
		}
		lostAt := time.Now()
		slog.Warn("the session of the writer lock ended: the control plane stops its work, " +
			"answers 503 and connects again")
		gate.wait(lostReason)
		c.stop()
		c = restart(ctx, o, gate, model, lostAt)
	}
	front.stop()
	if c != nil {
		c.stop()
	}
	return err
}

// errStartLost is the error of a start whose goroutine a write that found the database gone
// ended (see store.Unwritable).
var errStartLost = errors.New("the database connection was lost during the start of the " +
	"control plane")

// start takes the writer lock, builds the control plane on it and opens the gate to it.
// lostAt is when the control plane lost its last session of the writer lock, or zero at the
// first start. The start runs in a goroutine of its own: a write of it that finds the
// database gone ends that goroutine, not the goroutine of up.
func start(ctx context.Context, o options, gate *startGate, model *ollama.Control,
	lostAt time.Time) (*components, error) {
	work, cancel := context.WithCancel(ctx)
	done := make(chan *components, 1)
	err := errStartLost
	go func() {
		var c *components
		defer func() { done <- c }()
		c, err = startControlPlane(work, o, gate, model, lostAt)
	}()
	c := <-done
	if c == nil {
		cancel()
		return nil, err
	}
	c.cancel = cancel
	return c, nil
}

// startControlPlane builds the control plane on a new session of the writer lock, ends the
// work that the loss of the last session or the last stop interrupted, starts the work of
// the control plane, which runs until work ends, and opens the gate to its handler.
func startControlPlane(work context.Context, o options, gate *startGate,
	model *ollama.Control, lostAt time.Time) (_ *components, err error) {
	c, err := build(work, o, gate, model)
	if err != nil {
		return nil, err
	}
	defer c.releaseOnError(&err)
	if !lostAt.IsZero() {
		if err := recordReconnect(c, lostAt); err != nil {
			return nil, err
		}
	}
	if err := reconcile(work, c); err != nil {
		return nil, err
	}
	if err := recordPacks(c.db, c.log, o, c.packs); err != nil {
		return nil, err
	}
	handler, err := serveControlPlane(work, c, o, gate.wait)
	if err != nil {
		return nil, err
	}
	gate.open(work, handler, c.writer)
	logListening(c, o)
	return c, nil
}

// maxRestartPause is the longest pause between two tries of restart. A try costs one
// connection, and each second of the pause after the database is back is a second more of 503.
const maxRestartPause = 5 * time.Second

// restart starts the control plane again after its session of the writer lock ended at
// lostAt, or with a zero lostAt after the session that waited for the lock at the first start
// ended. It takes the lock as at the first start: it waits while another control plane
// holds it. After a start that fails, such as on a database that does not answer yet, it
// tries again after a pause that doubles up to maxRestartPause. It returns nil when ctx ends.
func restart(ctx context.Context, o options, gate *startGate, model *ollama.Control,
	lostAt time.Time) *components {
	pause := time.Second
	for {
		gate.wait(lostReason)
		c, err := start(ctx, o, gate, model, lostAt)
		if err == nil || ctx.Err() != nil {
			return c
		}
		slog.Warn("the control plane did not start again on the database; it tries again",
			"in", pause, "error", err)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(pause):
		}
		pause = min(2*pause, maxRestartPause)
	}
}

// recordReconnect records that the control plane holds the writer lock again after it lost
// its last session at lostAt, with the time that it had no database.
func recordReconnect(c *components, lostAt time.Time) error {
	outage := time.Since(lostAt).Round(time.Second)
	slog.Info("the control plane holds the writer lock again", "lost_at", timeText(lostAt),
		"outage", outage.String())
	_, err := c.log.Append(audit.Event{Type: "core.database_reconnected", Actor: "clanker",
		Summary: fmt.Sprintf("The control plane lost its database connection at %s and holds "+
			"the writer lock again after %s", timeText(lostAt), outage),
		Data: map[string]any{"lost_at": timeText(lostAt), "outage_seconds": outage.Seconds()}})
	if err != nil {
		return fmt.Errorf("record the reconnection to the database: %w", err)
	}
	return nil
}

// stop ends the work of the control plane and its session of the writer lock.
func (c *components) stop() {
	c.cancel()
	if err := c.writer.Close(); err != nil {
		slog.Error("end the session of the writer lock", "error", err)
	}
}

// serveControlPlane makes the handler of the API and the dashboard, and starts the loops of
// the control plane and its work. While the identity provider does not answer, waiting
// gets the reason that /healthz answers.
func serveControlPlane(ctx context.Context, c *components, o options,
	waiting func(reason string)) (http.Handler, error) {
	server := &api.Server{App: c.packs[0].Pack, Orch: c.orch, Audit: c.log, Forge: c.forge,
		Broker:  c.broker,
		Monitor: c.monitor, Notifier: c.notifier, Agent: c.agent, Detector: c.detector,
		Sim: c.sim, Clock: c.clock, Runners: c.dispatcher.Handler(), LocalModel: c.localModel,
		Version: version, Releases: &release.Checker{Client: release.Client{Version: version},
			Every: 24 * time.Hour}, Generated: c.generated,
		PublicURL: linkBase(o.addr, os.Getenv)}
	if o.demo && o.operator != "" {
		server.DefaultUser = operatorUserName(o.operator)
	}
	var err error
	if server.Web, err = builtDashboard(o.source); err != nil {
		return nil, err
	}
	if err := withSignIn(ctx, server, c, o, waiting); err != nil {
		return nil, err
	}
	handler, err := server.Handler()
	if err != nil {
		return nil, err
	}
	startLoops(ctx, c, server.Releases)
	if err := startWork(ctx, c, o); err != nil {
		return nil, err
	}
	return handler, nil
}

// builtDashboard returns the built dashboard of the source files, or nil when it is not
// built.
func builtDashboard(source fs.FS) (fs.FS, error) {
	if _, err := fs.Stat(source, "web/dist/index.html"); err != nil {
		slog.Warn("the dashboard is not built; only the API is served. Run `make web`")
		return nil, nil
	}
	web, err := fs.Sub(source, "web/dist")
	if err != nil {
		return nil, fmt.Errorf("open the built dashboard: %w", err)
	}
	return web, nil
}

// serveSink serves the webhook sink of the demo until ctx ends. It writes no database, so it
// runs for the whole program.
func serveSink(ctx context.Context, addr string) {
	if err := runSink(ctx, addr); err != nil {
		slog.Error("webhook sink", "error", err)
	}
}

// startLoops starts the notifier, the chat apps, the scheduler and the check for new
// releases.
func startLoops(ctx context.Context, c *components, releases *release.Checker) {
	go c.notifier.Run(ctx)
	go c.chat.run(ctx)
	go schedulerLoop(ctx, c)
	go releases.Watch(ctx)
}

// logListening says where the control plane answers.
func logListening(c *components, o options) {
	if o.demo {
		slog.Info("control plane listens", "dashboard", "http://"+o.addr,
			"agent_mode", c.agent.LLM.Mode(), "mail", "http://127.0.0.1:8025",
			"webhook_sink", "http://"+o.sinkAddr)
		return
	}
	slog.Info("control plane listens", "address", o.addr,
		"dashboard", linkBase(o.addr, os.Getenv), "agent_mode", c.agent.LLM.Mode())
}
