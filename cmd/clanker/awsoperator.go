package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/awstarget"
	"github.com/statik/site-reliability-clanker/internal/runner"
	"github.com/statik/site-reliability-clanker/internal/setup"
)

// standardParameterLimit is the largest value of a parameter in the standard tier of
// Parameter Store, in bytes.
const standardParameterLimit = 4096

// agentDeniedPath is the default of the input core_parameter_path of 00-bootstrap: no agent
// role can read a parameter at this path or below it. The settings of every installation
// are below it, so the deny covers all of them.
const agentDeniedPath = "/src"

var (
	rolePattern          = regexp.MustCompile(`^arn:aws[a-z-]*:iam::[0-9]{12}:role/.+$`)
	parameterPathPattern = regexp.MustCompile(`^(/[A-Za-z0-9_.-]+)+$`)
	accountPattern       = regexp.MustCompile(`^[0-9]{12}$`)
)

// awsTarget is an environment on AWS as the commands of the operator see it: the sign-in,
// which is a profile of the AWS configuration or the keys of the installer, and the bucket
// that holds the state of the layers.
type awsTarget struct {
	o       options
	session setup.AWS
	bucket  string
	out     io.Writer
}

// signInAWS checks the sign-in of the flags and asks STS who it is.
func signInAWS(ctx context.Context, o options) (setup.AWS, setup.Identity, error) {
	if (o.profile == "" && o.keys == nil) || o.region == "" {
		return setup.AWS{}, setup.Identity{}, errors.New("name the AWS profile and the " +
			"region of the environment: --profile NAME --region NAME")
	}
	session := setup.AWS{Profile: o.profile, Keys: o.keys, Region: o.region, Env: o.env,
		SDK: setup.NewSDK(o.awsClients)}
	if err := session.Validate(); err != nil {
		return setup.AWS{}, setup.Identity{}, err
	}
	identity, err := session.WhoAmI(ctx)
	if errors.Is(err, setup.ErrNeedsLogin) && o.keys == nil {
		return setup.AWS{}, setup.Identity{}, fmt.Errorf("%w. Sign in with `aws sso login "+
			"--profile %s`, or with the tool that gives the profile its credentials, and run "+
			"the command again", err, o.profile)
	}
	return session, identity, err
}

// openAWSTarget checks the sign-in and finds the bucket of the environment.
func openAWSTarget(ctx context.Context, o options, out io.Writer) (operator, error) {
	session, identity, err := signInAWS(ctx, o)
	if err != nil {
		return operator{}, err
	}
	if !accountPattern.MatchString(identity.Account) {
		return operator{}, fmt.Errorf("%s gave the account %q, which is not an AWS account "+
			"ID", session.SignInName(), identity.Account)
	}
	r, err := jobRunner(ctx, o, out)
	if err != nil {
		return operator{}, err
	}
	// OpenTofu and the programs that it starts, such as `clanker eks token`, use the sign-in
	// of the installer. Keys in the environment of the shell would win over a profile, so
	// the jobs of a profile get empty ones. Keys of the installer last for the step.
	if r.ExtraEnv, err = jobEnvironment(ctx, session); err != nil {
		return operator{}, err
	}
	// The inputs of the account, which the core gives the layers from
	// CLANKER_AWS_LAYER_VARIABLES. A destroy of 10-network needs image_registry.
	for _, name := range slices.Sorted(maps.Keys(o.layerVariables)) {
		r.ExtraEnv = append(r.ExtraEnv, "TF_VAR_"+name+"="+o.layerVariables[name])
	}
	t := awsTarget{o: o, session: session, bucket: stateBucket(o.env, identity.Account),
		out: out}
	return operator{target: t, o: o, r: r, cloud: setup.TargetAWS, bucket: t.bucket,
		signedIn: session.SignInName(), out: out}, nil
}

// jobEnvironment returns the variables of the sign-in and the region for the jobs of the
// layers.
func jobEnvironment(ctx context.Context, session setup.AWS) ([]string, error) {
	if session.Keys == nil {
		return []string{"AWS_PROFILE=" + session.Profile, "AWS_REGION=" + session.Region,
			"AWS_ACCESS_KEY_ID=", "AWS_SECRET_ACCESS_KEY=", "AWS_SESSION_TOKEN="}, nil
	}
	keys, err := session.Variables(ctx)
	if err != nil {
		return nil, err
	}
	return append([]string{"AWS_PROFILE=", "AWS_REGION=" + session.Region}, keys...), nil
}

// stateBucket is the bucket that layer 00-bootstrap creates for the state of the other
// layers. Its name follows the evidence bucket of the layer, clanker-<env>-evidence-<account>.
func stateBucket(env, account string) string {
	return "clanker-" + env + "-state-" + account
}

// vars are the inputs that a job gives to each layer on AWS (platform/CONTRACT.md).
func (t awsTarget) vars() map[string]string {
	return map[string]string{"env_name": t.o.env, "state_location": t.bucket,
		"region": t.o.region}
}

// bootstrapVars are the inputs of 00-bootstrap. core_parameter_path keeps its default, /src:
// the deny of the agent roles covers the settings of every installation in the account.
func (t awsTarget) bootstrapVars() map[string]string {
	vars := t.vars()
	vars["broker_principal"] = t.o.brokerPrincipal
	return vars
}

// backend is the s3 backend of a layer: the key <env>/<layer>.tfstate in the bucket.
func (t awsTarget) backend(layer string) map[string]string {
	return runner.S3Backend(t.bucket, t.o.region, t.o.env, layer)
}

// stateInBucket reports whether the bucket holds the state of layer 00-bootstrap. A
// bucket that does not exist holds none.
func (t awsTarget) stateInBucket(ctx context.Context) (bool, error) {
	key := t.o.env + "/" + bootstrapLayer + ".tfstate"
	held, err := t.session.ObjectExists(ctx, t.bucket, key)
	if err != nil {
		return false, fmt.Errorf("check whether the bucket %s holds the state of %s: %w",
			t.bucket, bootstrapLayer, err)
	}
	return held, nil
}

// guard is setup.GuardLayerPlan: the plan changes only resources with the tag of the
// environment.
func (t awsTarget) guard(plan []byte, layer, title string) (setup.PlanSummary, error) {
	return setup.GuardLayerPlan(plan, t.o.env, layer, title)
}

// checkOutputs refuses outputs that the control plane does not read as CLANKER_AWS_BOOTSTRAP.
func (t awsTarget) checkOutputs(text string) error {
	if _, err := awstarget.ParseBootstrap(text); err != nil {
		return fmt.Errorf("the outputs of %s are not a valid %s: %w", bootstrapLayer,
			bootstrapEnv, err)
	}
	return nil
}

// signIn leaves the job as it is: the jobs of the runner have the profile or the keys of the
// sign-in in their environment (jobEnvironment).
func (t awsTarget) signIn(j runner.Job) (runner.Job, error) { return j, nil }

// teardownSteps checks first that this machine reaches the API server of the cluster, which
// is private (#398): a machine without a path to it stops before any destroy.
func (t awsTarget) teardownSteps(ctx context.Context, found survey,
	clusterOutputs func(context.Context) ([]byte, error)) (clusterSteps, error) {
	if found.resources[clusterLayer] > 0 {
		if err := t.session.CheckClusterReach(ctx, nil, t.o.env, t.out); err != nil {
			return clusterSteps{}, err
		}
	}
	return t.awsSteps(found, clusterOutputs), nil
}

// checkBrokerPrincipal refuses a value of --broker-principal that is not an IAM role ARN.
func checkBrokerPrincipal(arn string) error {
	if !rolePattern.MatchString(arn) {
		return fmt.Errorf("--broker-principal %q is not valid: give the ARN of the IAM role "+
			"that the control plane runs as, from the outputs of its home stack", arn)
	}
	return nil
}

func checkBootstrapFlags(o options) error {
	if err := checkBrokerPrincipal(o.brokerPrincipal); err != nil {
		return err
	}
	if !parameterPathPattern.MatchString(o.parameterPath) {
		return fmt.Errorf("--parameter-path %q is not valid: give the Parameter Store path of "+
			"the settings of the control plane, for example /src/prod, with no / at the end",
			o.parameterPath)
	}
	if o.parameterPath != agentDeniedPath &&
		!strings.HasPrefix(o.parameterPath, agentDeniedPath+"/") {
		return fmt.Errorf("--parameter-path %s is outside %s: the permission boundary of the "+
			"agent roles denies reads of %s and below, so a plan could read settings at %s. "+
			"Keep the settings of the control plane below %s", o.parameterPath,
			agentDeniedPath, agentDeniedPath, o.parameterPath, agentDeniedPath)
	}
	return nil
}

// bootstrapAWS applies layer 00-bootstrap with the session of the profile, moves its state
// into the bucket that it creates, and prints the setting CLANKER_AWS_BOOTSTRAP. With a
// KMS key it also writes the setting to Parameter Store.
func bootstrapAWS(ctx context.Context, o options, out io.Writer) error {
	if err := checkBootstrapFlags(o); err != nil {
		return err
	}
	op, err := openAWSTarget(ctx, o, out)
	if err != nil {
		return err
	}
	return op.bootstrap(ctx)
}

// writeSetting prints the setting CLANKER_AWS_BOOTSTRAP and, with a KMS key, writes it
// below the parameter path of the control plane as a SecureString.
func (t awsTarget) writeSetting(ctx context.Context, setting []byte) error {
	name := t.o.parameterPath + "/" + bootstrapEnv
	fmt.Fprintf(t.out, "\nThe setting %s of the control plane. It holds no secret:\n%s\n",
		bootstrapEnv, setting)
	if t.o.kmsKey == "" {
		fmt.Fprintf(t.out, "\nIt was not written to Parameter Store. With --kms-key KEY the command "+
			"writes it as %s.\n", name)
		return nil
	}
	if len(setting) > standardParameterLimit {
		return fmt.Errorf("the setting %s has %d bytes, more than the %d of a parameter in "+
			"the standard tier: it was not written", bootstrapEnv, len(setting),
			standardParameterLimit)
	}
	if err := t.session.PutSecureParameter(ctx, name, t.o.kmsKey, setting); err != nil {
		return fmt.Errorf("write the setting %s to Parameter Store as %s: %w", bootstrapEnv,
			name, err)
	}
	fmt.Fprintf(t.out, "\nWritten to Parameter Store as %s, a SecureString with the KMS key %s.\n",
		name, t.o.kmsKey)
	return nil
}

// destroyAWS destroys each layer of an AWS environment that has resources, from 50-app down
// to 10-network, then moves the state of 00-bootstrap out of its bucket and destroys it.
// It reads the state of every layer first, and destroys nothing when one cannot be read.
func destroyAWS(ctx context.Context, o options, out io.Writer) error {
	if err := checkBrokerPrincipal(o.brokerPrincipal); err != nil {
		return err
	}
	op, err := openAWSTarget(ctx, o, out)
	if err != nil {
		return err
	}
	found, err := op.destroy(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "\n%s\n", found.result(o.env))
	return nil
}
