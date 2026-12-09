package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/statik/site-reliability-clanker/internal/setup/stack"
	"github.com/statik/site-reliability-clanker/internal/tofu"
)

// stackHome is the directory of one environment of a cloud on this machine.
type stackHome struct{ dir string }

func (h stackHome) stack() string  { return filepath.Join(h.dir, "stack") }
func (h stackHome) vars() string   { return filepath.Join(h.dir, "home.tfvars") }
func (h stackHome) state() string  { return filepath.Join(h.dir, "home.tfstate") }
func (h stackHome) data() string   { return filepath.Join(h.dir, "tfdata") }
func (h stackHome) record() string { return filepath.Join(h.dir, "install.json") }
func (h stackHome) layers() string { return filepath.Join(h.dir, "layers") }
func (h stackHome) build() string  { return filepath.Join(h.dir, "build") }

// jsonVars holds the inputs of the home stack on Google Cloud, which OpenTofu reads as JSON.
func (h stackHome) jsonVars() string { return filepath.Join(h.dir, "home.tfvars.json") }

// plan holds a plan of the home stack from its check until its apply. It holds the values
// of the plan in clear, passwords too, so only its owner reads it, and it is removed after.
func (h stackHome) plan() string { return filepath.Join(h.dir, "home.tfplan") }

// HomeOutputs are the outputs of the home stack that are not secret.
type HomeOutputs struct {
	CoreURL          string `json:"core_url"`
	IDPURL           string `json:"idp_url"`
	OIDCIssuer       string `json:"oidc_issuer"`
	AdminEmail       string `json:"admin_email"`
	ApproverEmail    string `json:"approver_email"`
	ParameterPath    string `json:"parameter_path"`
	ParameterKey     string `json:"parameter_key_arn"`
	CoreRole         string `json:"core_role_arn"`
	RunnerRepository string `json:"runner_repository_url"`
	ImageRegistry    string `json:"image_registry"`
	Cluster          string `json:"cluster_arn"`
	TargetGroup      string `json:"core_target_group_arn"`
	AutoScalingGroup string `json:"core_autoscaling_group"`
	CoreGroup        string `json:"core_security_group_id"`
	RunnerGroup      string `json:"runner_security_group_id"`
}

// stackSession gives one OpenTofu process the sign-in of a cloud: base without other
// credentials, with those of the session.
type stackSession interface {
	environment(ctx context.Context, base []string) ([]string, error)
}

// homeStack runs OpenTofu in the copy of the home stack of a cloud, with the state of the
// environment and the sign-in of session.
type homeStack struct {
	home    stackHome
	env     string
	session stackSession
	// files are the files of the stack (stack.AWS or stack.GCP), varsFile the file of its
	// inputs, and guard the plan guard of the stack.
	files    func() (fs.FS, error)
	varsFile string
	guard    func(data []byte, env, title string) (PlanSummary, error)
	// opentofu is the OpenTofu of the run, which its preflight chooses.
	opentofu tofu.Program
	// out gets the output of OpenTofu, line by line and redacted. errors are redacted too.
	out    io.Writer
	redact redactor
	// planned gets the summary of each plan before the guard decides on it.
	planned func(PlanSummary)
}

// phaseVars are the inputs of phase 2: the digest of the runner image and its tag, the
// release, which the lifecycle policy of its repository never expires, and the image of the
// core. Empty means phase 1.
type phaseVars struct {
	RunnerDigest string `json:"runner_digest,omitempty"`
	RunnerTag    string `json:"runner_tag,omitempty"`
	CoreImage    string `json:"core_image,omitempty"`
	// KeptTemplate is the version of the launch template of the core that its group keeps in
	// phase 1 of a run on an installation that exists. The record never holds it.
	KeptTemplate string `json:"-"`
}

func (p phaseVars) args() []string {
	args := []string{}
	if p.RunnerDigest != "" {
		args = append(args, "-var=runner_image_digest="+p.RunnerDigest)
	}
	if p.RunnerTag != "" {
		args = append(args, "-var=runner_image_tag="+p.RunnerTag)
	}
	if p.CoreImage != "" {
		args = append(args, "-var=core_image_id="+p.CoreImage)
	}
	if p.KeptTemplate != "" {
		args = append(args, "-var=core_launch_template_version="+p.KeptTemplate)
	}
	return args
}

// environment is the environment of OpenTofu: this one without the settings of OpenTofu
// and the sign-in of AWS, with the sign-in and the region of the session, the directory of
// the working data, the plugin cache and the realm of Keycloak.
func (s homeStack) environment(ctx context.Context) ([]string, error) {
	session, err := s.session.environment(ctx, os.Environ())
	if err != nil {
		return nil, err
	}
	env := []string{}
	for _, entry := range session {
		if !strings.HasPrefix(entry, "TF_") {
			env = append(env, entry)
		}
	}
	env = append(env, "TF_IN_AUTOMATION=1", "TF_INPUT=0", "TF_DATA_DIR="+s.home.data(),
		"TF_VAR_keycloak_realm="+stack.KeycloakRealm())
	return append(env, s.opentofu.Env()...), nil
}

// tofuStopTime is how long OpenTofu has to stop after an interrupt. It finishes the calls
// that run and writes its state; a create of a database can take minutes.
const tofuStopTime = 30 * time.Minute

func (s homeStack) tofu(ctx context.Context, capture io.Writer, args ...string) error {
	if s.opentofu.Path == "" {
		return errors.New("the run did not choose its OpenTofu before it used the home stack")
	}
	env, err := s.environment(ctx)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, s.opentofu.Path, args...)
	cmd.Dir = s.home.stack()
	cmd.Env = env
	// A stop sends one interrupt, so that OpenTofu ends the calls that run and saves its
	// state; a kill could leave a resource that the state does not know. OpenTofu has its own
	// process group: Ctrl+C in a terminal reaches only this program, and a second interrupt,
	// which makes OpenTofu stop at once, never comes from the terminal.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = tofuStopTime
	var tail bytes.Buffer
	fmt.Fprintf(s.out, "$ tofu %s\n", strings.Join(args, " "))
	cmd.Stderr = io.MultiWriter(&tail, s.out)
	cmd.Stdout = cmd.Stderr
	if capture != nil {
		cmd.Stdout = capture
	}
	if err := cmd.Run(); err != nil {
		return s.redact.err(fmt.Errorf("tofu %s in %s: %w: %s", args[0], s.home.stack(), err,
			lastPart(tail.String())))
	}
	return nil
}

// prepare writes a new copy of the stack from the files that this binary carries, and
// initializes it with the state file of the environment.
func (s homeStack) prepare(ctx context.Context) error {
	files, err := s.files()
	if err != nil {
		return fmt.Errorf("open the files of the home stack: %w", err)
	}
	if err := os.RemoveAll(s.home.stack()); err != nil {
		return fmt.Errorf("remove the copy of the home stack of an earlier run: %w", err)
	}
	err = fs.WalkDir(files, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		target := filepath.Join(s.home.stack(), filepath.FromSlash(name))
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		content, err := fs.ReadFile(files, name)
		if err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if strings.HasSuffix(name, ".sh") {
			mode = 0o755
		}
		return os.WriteFile(target, content, mode)
	})
	if err != nil {
		return fmt.Errorf("copy the home stack to %s: %w", s.home.stack(), err)
	}
	if err := s.protect(); err != nil {
		return err
	}
	return s.tofu(ctx, nil, "init", "-no-color", "-input=false",
		"-backend-config=path="+s.home.state())
}

// protect makes the state readable only by its owner: it holds the passwords.
func (s homeStack) protect() error {
	for _, path := range []string{s.home.state(), s.home.state() + ".backup"} {
		err := os.Chmod(path, 0o600)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("make %s readable only by you: %w", path, err)
		}
	}
	return nil
}

// apply plans the stack, checks the plan with guardPlan and applies that plan. title names
// the plan in the summary: the phase, or the removal.
func (s homeStack) apply(ctx context.Context, title string, phase phaseVars) error {
	return s.guarded(ctx, title, phase.args())
}

// guarded writes a plan to a file, refuses it when guardPlan does, and applies the plan of
// the file, so that what runs is what the guard read.
func (s homeStack) guarded(ctx context.Context, title string, options []string) error {
	file := s.home.plan()
	defer func() {
		if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(s.out, "Remove %s by hand: it holds the passwords of the home "+
				"stack, and its removal failed: %v\n", file, err)
		}
	}()
	args := append([]string{"plan", "-no-color", "-input=false", "-out=" + file,
		"-var-file=" + s.varsFile}, options...)
	if err := s.tofu(ctx, nil, args...); err != nil {
		return err
	}
	if err := s.check(ctx, title, file); err != nil {
		return err
	}
	err := s.tofu(ctx, nil, "apply", "-no-color", "-input=false", file)
	if protectErr := s.protect(); protectErr != nil {
		return errors.Join(err, protectErr)
	}
	return err
}

// check reads the plan of a file with `tofu show -json`, which prints its values in clear,
// so the JSON goes to no log. It reports the summary and refuses what the guard refuses.
func (s homeStack) check(ctx context.Context, title, file string) error {
	if err := os.Chmod(file, 0o600); err != nil {
		return fmt.Errorf("make the plan %s readable only by you: %w", file, err)
	}
	var shown bytes.Buffer
	if err := s.tofu(ctx, &shown, "show", "-json", "-no-color", file); err != nil {
		return err
	}
	summary, err := s.guard(shown.Bytes(), s.env, title)
	fmt.Fprintln(s.out, summary.String())
	if s.planned != nil {
		s.planned(summary)
	}
	return s.redact.err(err)
}

// destroy destroys the stack through a guarded plan and checks that its state holds no
// resource.
func (s homeStack) destroy(ctx context.Context, phase phaseVars) error {
	options := append([]string{"-destroy"}, phase.args()...)
	if err := s.guarded(ctx, removalTitle, options); err != nil {
		return err
	}
	left, err := s.resources(ctx)
	if err != nil {
		return err
	}
	if len(left) > 0 {
		return fmt.Errorf("the destroy ended, but the state still holds %d resources: %s",
			len(left), strings.Join(left, ", "))
	}
	return nil
}

// resources lists the addresses of the resources in the state.
func (s homeStack) resources(ctx context.Context) ([]string, error) {
	var listed bytes.Buffer
	if err := s.tofu(ctx, &listed, "state", "list"); err != nil {
		return nil, err
	}
	return strings.Fields(listed.String()), nil
}

// outputs reads the outputs of the home stack on AWS that are not secret.
func (s homeStack) outputs(ctx context.Context) (HomeOutputs, error) {
	var outputs HomeOutputs
	err := s.publicOutputs(ctx, &outputs)
	return outputs, err
}

// publicOutputs reads the outputs of the stack that are not secret into a struct with the
// names of the outputs as JSON names. `tofu output -json` prints the secret ones too, so
// its output goes to no log.
func (s homeStack) publicOutputs(ctx context.Context, into any) error {
	var printed bytes.Buffer
	if err := s.tofu(ctx, &printed, "output", "-json", "-no-color"); err != nil {
		return err
	}
	var all map[string]struct {
		Sensitive bool            `json:"sensitive"`
		Value     json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(printed.Bytes(), &all); err != nil {
		return fmt.Errorf("read the outputs of the home stack: %w", err)
	}
	public := map[string]json.RawMessage{}
	for name, output := range all {
		if !output.Sensitive {
			public[name] = output.Value
		}
	}
	text, err := json.Marshal(public)
	if err != nil {
		return fmt.Errorf("read the outputs of the home stack: %w", err)
	}
	if err := json.Unmarshal(text, into); err != nil {
		return fmt.Errorf("read the outputs of the home stack: %w", err)
	}
	return nil
}
