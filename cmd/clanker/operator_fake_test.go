package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/statik/site-reliability-clanker/internal/awsdenial"
	"github.com/statik/site-reliability-clanker/internal/setup"
	"github.com/statik/site-reliability-clanker/internal/setup/awstest"
)

// fakeTofu stands in for tofu in the tests of bootstrap and destroy. It keeps state: init
// records the backend in the directory for the working data, as tofu does, and refuses a
// different backend there unless it migrates. An s3 state is a file in $FAKE_DIR/s3, a gcs
// state is <bucket>/<prefix>/default.tfstate in $FAKE_DIR/gcs, as the gcs backend names its
// object, and a local state is the file of the path. plan writes the kind of the plan, apply
// or destroy, to its plan file, and show prints $FAKE_DIR/<kind>-plan.json. apply of a
// destroy plan empties the state, any other apply writes $FAKE_DIR/applied.json to it.
// `state pull` prints the state (or an empty state), and a state with the word unreadable
// cannot be read. Each call adds a line "<stack>|<backend of the stack>|<args>" to $FAKE_DIR/calls,
// where PLAN stands for the path of a plan file. $FAKE_DIR/session holds the AWS sign-in of
// the last call, and each call adds a line with its Google sign-in to
// $FAKE_DIR/google-session.
const fakeTofu = `#!/bin/sh
own=own-backend
if [ -f backend_override.tf ]; then own=local-backend; fi
args="$(echo "$*" | sed -e 's#-out=[^ ]*#-out=PLAN#' -e 's#[^ ]*[.]tfplan#PLAN#g')"
echo "$(basename "$PWD")|$own|$args" >>"$FAKE_DIR/calls"
echo "${AWS_PROFILE-unset}|${AWS_ACCESS_KEY_ID-unset}" >"$FAKE_DIR/session"
echo "${GOOGLE_OAUTH_ACCESS_TOKEN-unset}|${GOOGLE_APPLICATION_CREDENTIALS-unset}|\
${CLOUDSDK_AUTH_ACCESS_TOKEN-unset}" >>"$FAKE_DIR/google-session"
data="${TF_DATA_DIR:-.terraform}"
recorded="$data/fake-backend"
state_file() {
  case "$1" in
  local:*) echo "${1#local:}" ;;
  s3:*) echo "$FAKE_DIR/s3/$(echo "${1#s3:}" | tr / _)" ;;
  gcs:*) echo "$FAKE_DIR/gcs/${1#gcs:}/default.tfstate" ;;
  esac
}
current="$(cat "$recorded" 2>/dev/null)"
case "$1" in
init)
  target=""
  migrate=no
  for arg in "$@"; do
    case "$arg" in
    -backend-config=key=*) target="s3:${arg#-backend-config=key=}" ;;
    -backend-config=bucket=*) bucket="${arg#-backend-config=bucket=}" ;;
    -backend-config=prefix=*) target="gcs:$bucket/${arg#-backend-config=prefix=}" ;;
    -backend-config=path=*) target="local:${arg#-backend-config=path=}" ;;
    -migrate-state) migrate=yes ;;
    esac
  done
  mkdir -p "$data"
  if [ "$migrate" = yes ]; then
    from="$(state_file "$current")"
    to="$(state_file "$target")"
    mkdir -p "$(dirname "$to")"
    if [ -f "$from" ]; then cp "$from" "$to"; fi
  elif [ -n "$current" ] && [ "$current" != "$target" ]; then
    echo "Error: Backend configuration changed" >&2
    exit 1
  fi
  echo "$target" >"$recorded"
  ;;
plan)
  out=""
  kind=apply
  for arg in "$@"; do
    case "$arg" in
    -out=*) out="${arg#-out=}" ;;
    -destroy) kind=destroy ;;
    esac
  done
  echo "$kind" >"$out"
  ;;
show)
  for arg in "$@"; do last="$arg"; done
  cat "$FAKE_DIR/$(cat "$last")-plan.json"
  ;;
apply)
  for arg in "$@"; do last="$arg"; done
  kind=apply
  case "$last" in *.tfplan) kind="$(cat "$last")" ;; esac
  file="$(state_file "$current")"
  mkdir -p "$(dirname "$file")"
  if [ "$kind" = destroy ]; then
    echo '{"version":4,"resources":[]}' >"$file"
  else
    cp "$FAKE_DIR/applied.json" "$file"
  fi
  ;;
state)
  file="$(state_file "$current")"
  if [ ! -f "$file" ]; then
    echo '{"version":4,"serial":0,"resources":[]}'
  elif grep -q unreadable "$file"; then
    echo "Error: Failed to load state" >&2
    exit 1
  else
    cat "$file"
  fi
  ;;
output) cat "$FAKE_DIR/outputs.json" ;;
esac
`

// appliedState is the state that an apply with fakeTofu writes: a resource of the state
// bucket and one more.
const appliedState = `{"version":4,"resources":[
  {"module":"module.state_bucket","mode":"managed","type":"aws_s3_bucket","name":"this",
   "instances":[{}]},
  {"mode":"managed","type":"aws_iam_role","name":"planner","instances":[{}]}]}`

// applyPlan and destroyPlan are what `tofu show -json` prints for a plan in the fake: an
// apply that changes nothing, and a destroy of a bucket of the environment.
const (
	applyPlan   = `{"format_version":"1.2","resource_changes":[]}`
	destroyPlan = `{"format_version":"1.2","resource_changes":[{"address":` +
		`"module.state_bucket.aws_s3_bucket.this","mode":"managed","type":"aws_s3_bucket",` +
		`"change":{"actions":["delete"],"before":{"id":"clanker-test-env-state-000000000000",` +
		`"tags_all":{"clanker_env":"test-env"}}}}]}`
)

// destroyCall starts the arguments of the plan of a destroy.
const destroyCall = "plan -no-color -input=false -out=PLAN -destroy"

// stateWithoutBucket is a local state of 00-bootstrap from an apply that stopped before the
// state bucket existed.
const stateWithoutBucket = `{"version":4,"resources":[
  {"mode":"managed","type":"aws_iam_policy","name":"boundary","instances":[{}]}]}`

// printedOutputs is what `tofu output -json` prints for 00-bootstrap in the fake: the
// outputs of the layer and one sensitive output, which the setting leaves out.
const printedOutputs = `{
  "admin_secret": {"sensitive": true, "type": "string", "value": "secret-from-tofu"},
  "clanker_ttl": {"sensitive": false, "type": "string", "value": "168"},
  "evidence_bucket": {"sensitive": false, "type": "string", "value": "evidence"},
  "identities": {"sensitive": false, "type": ["map", "string"],
    "value": {"planner": "arn:aws:iam::000000000000:role/clanker/planner"}},
  "permission_guard": {"sensitive": false, "type": "string", "value": "guard"},
  "state_backend": {"sensitive": false, "type": ["map", "string"], "value": {
    "bucket": "state", "encrypt": "true", "region": "us-east-1", "use_lockfile": "true"}},
  "workload_role_path": {"sensitive": false, "type": "string", "value": "/clanker/"}
}`

// operatorFake is a stand-in for tofu and for the AWS account, with a checkout and a data
// directory.
type operatorFake struct {
	t       *testing.T
	dir     string
	source  string
	dataDir string
	// stateInBucket says that the state bucket holds the state of 00-bootstrap.
	stateInBucket bool
	account       *awstest.Account
}

func newOperatorFake(t *testing.T) *operatorFake {
	t.Helper()
	bin := t.TempDir()
	f := &operatorFake{t: t, dir: t.TempDir(), source: t.TempDir(), dataDir: t.TempDir()}
	f.account = &awstest.Account{ID: "000000000000", OnCall: func(awstest.Call) error {
		bucket := awstest.Bucket{Name: "clanker-test-env-state-000000000000"}
		if f.stateInBucket {
			bucket.Objects = []string{"test-env/00-bootstrap.tfstate"}
		}
		f.account.Buckets = []awstest.Bucket{bucket}
		return nil
	}}
	awstest.Start(t, f.account)
	if err := os.WriteFile(filepath.Join(bin, "tofu"), []byte(fakeTofu), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_DIR", f.dir)
	t.Setenv("TF_DATA_DIR", "")
	os.Unsetenv("TF_DATA_DIR")
	for name, text := range map[string]string{"applied.json": appliedState,
		"outputs.json": printedOutputs, "apply-plan.json": applyPlan,
		"destroy-plan.json": destroyPlan} {
		f.write(filepath.Join(f.dir, name), text)
	}
	for _, layer := range []string{"aws/00-bootstrap", "aws/10-network", "aws/20-cluster",
		"aws/30-data", "aws/40-platform", "aws/50-app", "local/00-bootstrap"} {
		f.write(filepath.Join(f.source, "platform", "stacks", layer, "main.tf"), "# stack\n")
	}
	return f
}

func (f *operatorFake) write(path, text string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *operatorFake) options() options {
	return options{dataDir: f.dataDir, sourceDir: f.source, source: os.DirFS(f.source),
		env: "test-env", cloud: "aws", profile: "test-profile", region: "us-east-1",
		brokerPrincipal: "arn:aws:iam::000000000000:role/test-core",
		parameterPath:   "/src/test", kmsKey: "alias/test", awsClients: identityClients{}}
}

// identityClients stand in for the AWS SDK: a profile has fixed keys, and STS answers with
// the account of the fake.
type identityClients struct{}

func (identityClients) Profile(_ context.Context, _, region string) (aws.Config, error) {
	return aws.Config{Region: region, Credentials: credentials.NewStaticCredentialsProvider(
		"AKIAFIXTUREOPERATOR1", "fixture-operator-secret", "")}, nil
}

func (identityClients) STS(aws.Config) setup.STSAPI { return identitySTS{} }

func (identityClients) Toolbox(aws.Config) awsdenial.ToolboxAPI { return nil }

func (identitySTS) DecodeAuthorizationMessage(context.Context,
	*sts.DecodeAuthorizationMessageInput, ...func(*sts.Options)) (
	*sts.DecodeAuthorizationMessageOutput, error) {
	return nil, errors.New("the fake STS decodes no message")
}

type identitySTS struct{}

func (identitySTS) GetCallerIdentity(context.Context, *sts.GetCallerIdentityInput,
	...func(*sts.Options)) (*sts.GetCallerIdentityOutput, error) {
	return &sts.GetCallerIdentityOutput{Account: aws.String("000000000000"),
		Arn: aws.String("arn:aws:iam::000000000000:user/t")}, nil
}

// awsCalls returns the calls of the AWS SDK, each as its operation and its parameters.
func (f *operatorFake) awsCalls() []string {
	calls := []string{}
	for _, call := range f.account.Calls() {
		calls = append(calls, call.Operation+" "+call.Params.Encode())
	}
	return calls
}

// put returns the call that wrote the setting to Parameter Store, or nil.
func (f *operatorFake) put() *awstest.Call {
	calls := f.account.Calls("ssm PutParameter")
	if len(calls) == 0 {
		return nil
	}
	return &calls[len(calls)-1]
}

// calls returns the lines that fakeTofu wrote.
func (f *operatorFake) calls() []string {
	f.t.Helper()
	recorded, err := os.ReadFile(filepath.Join(f.dir, "calls"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(recorded)), "\n")
}

// callsOf returns the calls of the stack of a layer whose arguments start with prefix.
func (f *operatorFake) callsOf(layer, prefix string) []string {
	found := []string{}
	for _, call := range f.calls() {
		parts := strings.SplitN(call, "|", 3)
		if parts[0] == layer && strings.HasPrefix(parts[2], prefix) {
			found = append(found, call)
		}
	}
	return found
}

// s3Path is the file of the fake bucket that holds the state of a layer.
func (f *operatorFake) s3Path(layer string) string {
	return filepath.Join(f.dir, "s3", "test-env_"+layer+".tfstate")
}

// localState is the state file of 00-bootstrap in the state directory.
func (f *operatorFake) localState() string {
	return filepath.Join(f.dataDir, "state", "test-env", "00-bootstrap.tfstate")
}

func exists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return true
}
