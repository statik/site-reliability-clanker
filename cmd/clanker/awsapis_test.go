package main

import (
	"context"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"

	"github.com/statik/site-reliability-clanker/internal/awsdenial/denialtest"
)

func TestTheCoreUsesTheRealAWSWithoutTheFlagAndTheSetting(t *testing.T) {
	apis, err := chooseAWSAPIs(false, environment(nil))
	if err != nil || apis.sts == nil || apis.ecs == nil || apis.parameters == nil ||
		apis.metadata == nil || apis.toolbox == nil || apis.decode == nil || apis.iam == nil ||
		apis.cloudtrail == nil {
		t.Fatalf("clients %+v, error %v; want the clients of AWS", apis, err)
	}
}

func TestTheTestEndpointNeedsTheFlagAndTheFlagNeedsTheEndpoint(t *testing.T) {
	cases := []struct {
		fake     bool
		endpoint string
		want     string
	}{
		{false, "http://127.0.0.1:7290", testEndpointEnv + " is set, and it is for the checks"},
		{true, "", "--fake-aws is for the checks only and needs " + testEndpointEnv},
		{true, "ftp://127.0.0.1:7290", "is not an http or https URL"},
		{true, "http://10.0.1.5:7290", "is not on the loopback interface"},
		{true, "https://ssm.eu-west-1.amazonaws.com", "is not on the loopback interface"},
		{true, "127.0.0.1:7290", "is not an http or https URL"},
	}
	for _, c := range cases {
		getenv := environment(map[string]string{testEndpointEnv: c.endpoint})
		if _, err := chooseAWSAPIs(c.fake, getenv); err == nil ||
			!strings.Contains(err.Error(), c.want) {
			t.Errorf("flag %v, endpoint %q: error %v, want %q", c.fake, c.endpoint, err,
				c.want)
		}
	}
}

// awsStandIn is a stand-in for AWS that records the target of each call and answers each
// with an empty page of parameters.
type awsStandIn struct {
	mu      sync.Mutex
	targets []string
}

func (s *awsStandIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	s.mu.Lock()
	s.targets = append(s.targets, r.Header.Get("X-Amz-Target"))
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/x-amz-json-1.1")
	_, _ = w.Write([]byte(`{"Parameters": []}`))
}

func TestTheFlagSendsTheCallsToTheStandIn(t *testing.T) {
	stand := &awsStandIn{}
	server := httptest.NewServer(stand)
	defer server.Close()
	getenv := environment(map[string]string{testEndpointEnv: server.URL})
	apis, err := chooseAWSAPIs(true, getenv)
	if err != nil {
		t.Fatal(err)
	}
	_, err = apis.parameters("eu-west-1").GetParametersByPath(context.Background(),
		&ssm.GetParametersByPathInput{Path: aws.String("/src/check")})
	if err != nil {
		t.Fatal(err)
	}
	if len(stand.targets) != 1 || stand.targets[0] != "AmazonSSM.GetParametersByPath" {
		t.Errorf("the stand-in got %v, want one call of GetParametersByPath", stand.targets)
	}
	if _, err := apis.metadata().GetMetadata(context.Background(), nil); err == nil ||
		!strings.Contains(err.Error(), "set CLANKER_CORE_URL") {
		t.Errorf("metadata error %v, want a request for CLANKER_CORE_URL", err)
	}
}

// With --fake-aws the reasons of the access denials of a failed job come from the stand-in,
// and on the local target the core reads none.
func TestTheCoreReadsTheReasonsOfDenialsFromTheStandInWithTheFlag(t *testing.T) {
	standIn := denialtest.New(t)
	getenv := environment(map[string]string{testEndpointEnv: "http://127.0.0.1:9",
		testEndpointEnv + "_IAM_TOOLBOX": standIn.URL, testEndpointEnv + "_STS": standIn.URL})
	apis, err := chooseAWSAPIs(true, getenv)
	if err != nil {
		t.Fatal(err)
	}
	explain := denialsHook(options{cloud: "aws", aws: apis}, "eu-west-1")
	reasons := explain(context.Background(), denialtest.TagRoleError+"\n"+
		denialtest.EncodedError)
	if len(reasons) != 2 || !strings.Contains(reasons[0], "explicit deny: iam:TagRole") ||
		!strings.Contains(reasons[1], "explicit deny: ec2:RunInstances") {
		t.Fatalf("reasons %q, want the reasons of the stand-in", reasons)
	}
	want := []string{"details " + denialtest.TagRoleID + " us-east-1", "decode eu-west-1"}
	if got := standIn.Recorded(); !reflect.DeepEqual(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
	if denialsHook(options{cloud: "local", aws: apis}, "") != nil {
		t.Error("the local target reads reasons of denials")
	}
}

func TestEachSettingOfTheChecksNeedsTheFlag(t *testing.T) {
	for _, name := range []string{testCAEnv, testEndpointEnv + "_ECS",
		testEndpointEnv + "_BEDROCK", testEndpointEnv + "_SSM", testEndpointEnv + "_STS",
		testEndpointEnv + "_IAM_TOOLBOX", testEndpointEnv + "_IAM",
		testEndpointEnv + "_CLOUDTRAIL"} {
		getenv := environment(map[string]string{name: "http://127.0.0.1:7290"})
		if _, err := chooseAWSAPIs(false, getenv); err == nil ||
			!strings.Contains(err.Error(), name+" is set, and it is for the checks only") {
			t.Errorf("%s without --fake-aws: error %v, want a refusal", name, err)
		}
	}
}

func TestAServiceEndpointMustBeOnTheLoopbackInterface(t *testing.T) {
	getenv := environment(map[string]string{testEndpointEnv: "http://127.0.0.1:7290",
		testEndpointEnv + "_ECS": "https://ecs.eu-west-1.amazonaws.com"})
	if _, err := chooseAWSAPIs(true, getenv); err == nil ||
		!strings.Contains(err.Error(), testEndpointEnv+"_ECS: ") ||
		!strings.Contains(err.Error(), "is not on the loopback interface") {
		t.Errorf("error %v, want a refusal of the endpoint of ECS", err)
	}
}

func TestTheCABundleMustHoldACertificate(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(empty, []byte("no certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{empty: "holds no PEM certificate",
		filepath.Join(t.TempDir(), "missing.pem"): "no such file"} {
		getenv := environment(map[string]string{testEndpointEnv: "https://127.0.0.1:9297",
			testCAEnv: file})
		if _, err := chooseAWSAPIs(true, getenv); err == nil ||
			!strings.Contains(err.Error(), testCAEnv+": ") ||
			!strings.Contains(err.Error(), want) {
			t.Errorf("CA file %s: error %v, want %q", file, err, want)
		}
	}
}

// signedBy returns the access key ID in the Authorization header of a signed request.
func signedBy(r *http.Request) string {
	_, credential, _ := strings.Cut(r.Header.Get("Authorization"), "Credential=")
	key, _, _ := strings.Cut(credential, "/")
	return key
}

func TestAnHTTPSStandInGetsTheCallsOfItsServiceWithTheKeysOfTheEnvironment(t *testing.T) {
	type call struct{ target, key, token string }
	var mu sync.Mutex
	calls := map[string][]call{}
	record := func(name string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			mu.Lock()
			calls[name] = append(calls[name], call{r.Header.Get("X-Amz-Target"), signedBy(r),
				r.Header.Get("X-Amz-Security-Token")})
			mu.Unlock()
			w.Header().Set("Content-Type", "application/x-amz-json-1.1")
			_, _ = w.Write([]byte(`{"Parameters": [], "tasks": [], "failures": []}`))
		})
	}
	emulator := httptest.NewTLSServer(record("emulator"))
	defer emulator.Close()
	docker := httptest.NewServer(record("docker"))
	defer docker.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	pemBlock := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE",
		Bytes: emulator.Certificate().Raw})
	if err := os.WriteFile(ca, pemBlock, 0o600); err != nil {
		t.Fatal(err)
	}
	getenv := environment(map[string]string{testEndpointEnv: emulator.URL, testCAEnv: ca,
		testEndpointEnv + "_ECS": docker.URL, "AWS_ACCESS_KEY_ID": "EMULATORSESSION",
		"AWS_SECRET_ACCESS_KEY": "secret", "AWS_SESSION_TOKEN": "session-token"})
	apis, err := chooseAWSAPIs(true, getenv)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := apis.parameters("us-east-1").GetParametersByPath(ctx,
		&ssm.GetParametersByPathInput{Path: aws.String("/src/check")}); err != nil {
		t.Fatal(err)
	}
	if _, err := apis.ecs("us-east-1").DescribeTasks(ctx,
		&ecs.DescribeTasksInput{Tasks: []string{"task"}}); err != nil {
		t.Fatal(err)
	}
	want := map[string][]call{
		"emulator": {{"AmazonSSM.GetParametersByPath", "EMULATORSESSION", "session-token"}},
		"docker": {{"AmazonEC2ContainerServiceV20141113.DescribeTasks", "EMULATORSESSION",
			"session-token"}},
	}
	if !reflect.DeepEqual(calls, want) {
		t.Errorf("calls %+v, want %+v", calls, want)
	}
}

func TestAnHTTPSStandInNeedsItsCertificate(t *testing.T) {
	emulator := httptest.NewTLSServer(&awsStandIn{})
	defer emulator.Close()
	apis, err := chooseAWSAPIs(true, environment(map[string]string{
		testEndpointEnv: emulator.URL}))
	if err != nil {
		t.Fatal(err)
	}
	_, err = apis.parameters("us-east-1").GetParametersByPath(context.Background(),
		&ssm.GetParametersByPathInput{Path: aws.String("/src/check")})
	if err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("error %v, want a refusal of the certificate of the stand-in", err)
	}
}

func TestParameterStoreCannotGiveASettingOfTheChecks(t *testing.T) {
	t.Setenv(parameterPathEnv, "/src/prod")
	t.Setenv(regionEnv, "eu-west-1")
	for _, name := range []string{testEndpointEnv, testEndpointEnv + "_ECS", testCAEnv} {
		store := &oneStore{parameters: []types.Parameter{
			{Name: aws.String("/src/prod/" + name), Value: aws.String("http://127.0.0.1:1")},
		}}
		err := loadParameters(context.Background(), options{cloud: "aws"}, store.open)
		if err == nil || !strings.Contains(err.Error(), "/src/prod/"+name+" is for the "+
			"checks only, and Parameter Store cannot give it") {
			t.Errorf("%s: error = %v, want a refusal of the parameter", name, err)
		}
		if value, set := os.LookupEnv(name); set {
			t.Errorf("%s is in the environment: %q", name, value)
		}
	}
}
