package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/setup/awstest"
	"github.com/statik/site-reliability-clanker/internal/teardown/kubetest"
)

const (
	claimNamespace = "jupyterhub"
	claimPod       = "/api/v1/namespaces/jupyterhub/pods/jupyter-1"
	envoyService   = "/api/v1/namespaces/envoy-gateway-system/services/clanker-envoy"
)

// withUserServer adds the claim of a pack, the server of a JupyterHub user that mounts it,
// and the Service of the gateway that the cloud gives a load balancer.
func withUserServer(s *kubetest.Server) {
	s.Add(kubetest.Claim(claimNamespace, "jupyterhub-shared",
		map[string]string{"clanker_layer": "40-platform"}))
	s.Add(kubetest.Pod(claimNamespace, "jupyter-1", "jupyterhub-shared", nil))
	s.Add(kubetest.Service("envoy-gateway-system", "clanker-envoy", "LoadBalancer"))
}

func writeKubeconfig(t *testing.T, s *kubetest.Server) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(path, s.Kubeconfig(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestClaimReleaseEndsThePodsWithTheKubeconfigOfTheJob(t *testing.T) {
	s := kubetest.Start(t)
	s.Token = "job-token"
	withUserServer(s)
	t.Setenv("KUBE_CONFIG_PATH", writeKubeconfig(t, s))
	var out bytes.Buffer
	err := runClaim(context.Background(), []string{"release", "--namespace", claimNamespace,
		"--claim", "jupyterhub-shared", "--timeout", "5s"}, &out)
	if err != nil {
		t.Fatal(err)
	}
	if s.Has(claimPod) {
		t.Error("the pod that mounts the claim is left")
	}
	if !strings.Contains(out.String(), "Deleted: pod jupyter-1") {
		t.Errorf("output = %q", out.String())
	}
}

func TestClaimReleaseOnEKSSignsWithTheAWSKeysOfTheEnvironment(t *testing.T) {
	s := kubetest.Start(t)
	withUserServer(s)
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIAFIXTUREJOBKEY001")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "fixture-job-secret")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("KUBE_CONFIG_PATH", "")
	err := runClaim(context.Background(), []string{"release", "--namespace", claimNamespace,
		"--claim", "jupyterhub-shared", "--eks-cluster", "clanker-test", "--region",
		"us-east-1", "--server", s.URL, "--ca-data", s.CAData()}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	checkEKSTokens(t, s)
}

// checkEKSTokens checks that each request to the cluster carried an EKS token.
func checkEKSTokens(t *testing.T, s *kubetest.Server) {
	t.Helper()
	for _, header := range s.Authorizations() {
		if !strings.HasPrefix(header, "Bearer k8s-aws-v1.") {
			t.Fatalf("a request had the authorization %q, want an EKS token", header)
		}
	}
}

func TestClaimReleaseRefusesWhatItCannotDo(t *testing.T) {
	t.Setenv("KUBE_CONFIG_PATH", "")
	cases := map[string]struct {
		args []string
		want string
	}{
		"no command": {nil, "usage: clanker claim release"},
		"no claim":   {[]string{"release", "--namespace", "a"}, "usage"},
		"a timeout of zero": {[]string{"release", "--namespace", "a", "--claim", "b",
			"--timeout", "0s"}, "usage"},
		"no kubeconfig": {[]string{"release", "--namespace", "a", "--claim", "b"},
			"set KUBE_CONFIG_PATH"},
		"an EKS cluster without its API server": {[]string{"release", "--namespace", "a",
			"--claim", "b", "--eks-cluster", "c", "--region", "us-east-1"}, "needs its region, " +
			"its API server and its certificate authority"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			err := runClaim(context.Background(), c.args, io.Discard)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want %q", err, c.want)
			}
		})
	}
}

// The API server is private (#398): a machine that does not reach it destroys nothing. The
// endpoint is an address of TEST-NET-1, which no route reaches.
func TestDestroyOnAWSStopsWhenThisMachineDoesNotReachThePrivateAPIServer(t *testing.T) {
	f := newOperatorFake(t)
	withAllLayerStates(f)
	f.account.EKSEndpoints = []awstest.EKSEndpoint{{Name: "clanker-test-env",
		Endpoint: "https://192.0.2.1", VPC: "vpc-0000000a"}}
	err := destroyAWS(context.Background(), f.options(), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "cannot reach the private API server of "+
		"the EKS cluster clanker-test-env") {
		t.Fatalf("error = %v, want the stop before the destroy", err)
	}
	if order, _, _, _ := destroyOrder(f.calls()); len(order) != 0 {
		t.Errorf("destroyed %q, want nothing", order)
	}
}

// The step of 30-data deletes the class gp2 of EKS with the AWS keys of the job.
func TestRemoveGP2DeletesTheClassOfEKSWithTheAWSKeysOfTheJob(t *testing.T) {
	isolateAWS(t)
	s := kubetest.Start(t)
	s.Add(kubetest.StorageClass("gp2", "kubernetes.io/aws-ebs"))
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIAFIXTUREJOBKEY001")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "fixture-job-secret")
	var out bytes.Buffer
	err := runEKS(context.Background(), []string{"remove-gp2", "--cluster", "clanker-test",
		"--region", "us-east-1", "--server", s.URL, "--ca-data", s.CAData()}, &out)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(s.Requests(), "DELETE /apis/storage.k8s.io/v1/storageclasses/gp2") {
		t.Errorf("requests = %q, want the DELETE of gp2", s.Requests())
	}
	if !strings.Contains(out.String(), "Deleted the StorageClass gp2") {
		t.Errorf("output = %q", out.String())
	}
	checkEKSTokens(t, s)
}

func TestRemoveGP2NeedsTheCluster(t *testing.T) {
	isolateAWS(t)
	cases := map[string]struct {
		args []string
		want string
	}{
		"no cluster": {[]string{"remove-gp2", "--region", "us-east-1"},
			"usage: clanker eks remove-gp2"},
		"an argument too many": {[]string{"remove-gp2", "--cluster", "c", "extra"},
			"usage: clanker eks remove-gp2"},
		"no API server": {[]string{"remove-gp2", "--cluster", "c", "--region", "us-east-1"},
			"needs its region, its API server and its certificate authority"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			err := runEKS(context.Background(), c.args, io.Discard)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want %q", err, c.want)
			}
		})
	}
}

func TestTheClusterStepsRunOnlyAroundThePlatformLayer(t *testing.T) {
	s := kubetest.Start(t)
	s.Token = "admin-token"
	withUserServer(s)
	data, err := os.ReadFile(writeKubeconfig(t, s))
	if err != nil {
		t.Fatal(err)
	}
	steps := localSteps(data, io.Discard)
	steps.timeout = 5 * time.Second
	for _, layer := range []string{"50-app", "30-data", "20-cluster"} {
		runSteps(t, layer, steps.before, steps.after)
	}
	if len(s.Requests()) != 0 {
		t.Fatalf("the steps called the cluster around another layer: %q", s.Requests())
	}
	runSteps(t, "40-platform", steps.before)
	if s.Has(claimPod) || !s.Has(envoyService) {
		t.Fatalf("before 40-platform the pod must go and the Service stay: %q", s.Paths())
	}
	runSteps(t, "40-platform", steps.after)
	if s.Has(envoyService) {
		t.Error("after 40-platform the Service of type LoadBalancer is left")
	}
}

// runSteps runs each step for a layer and fails the test on an error.
func runSteps(t *testing.T, layer string,
	each ...func(context.Context, string) error) {
	t.Helper()
	for _, step := range each {
		if err := step(context.Background(), layer); err != nil {
			t.Fatal(err)
		}
	}
}

func TestALocalEnvironmentWithoutAClusterHasNoSteps(t *testing.T) {
	steps := localSteps(nil, io.Discard)
	runSteps(t, "40-platform", steps.before, steps.after)
}

// stepOrder returns a check for each deletion in the cluster: the pod goes between the
// destroy of 50-app and of 40-platform, and the Service between 40-platform and 30-data.
func stepOrder(t *testing.T, f *operatorFake) func(string) {
	destroyed := func(layer string) bool { return len(f.callsOf(layer, destroyCall)) > 0 }
	return func(path string) {
		switch {
		case path == claimPod && (!destroyed("50-app") || destroyed("40-platform")):
			t.Errorf("the pod was deleted outside the step between 50-app and 40-platform")
		case path == envoyService && (!destroyed("40-platform") || destroyed("30-data")):
			t.Errorf("the Service was deleted outside the step between 40-platform and 30-data")
		}
	}
}

// withAllLayerStates puts a state with resources into the fake bucket for every layer.
func withAllLayerStates(f *operatorFake) {
	for _, layer := range []string{"00-bootstrap", "10-network", "20-cluster", "30-data",
		"40-platform", "50-app"} {
		f.write(f.s3Path(layer), appliedState)
	}
}

// The removal on AWS stops the pods on the claim after 50-app and before 40-platform, and
// removes the load balancer of the gateway after 40-platform and before 30-data.
func TestDestroyOnAWSRunsTheClusterStepsAroundThePlatformLayer(t *testing.T) {
	f := newOperatorFake(t)
	withAllLayerStates(f)
	s := kubetest.Start(t)
	withUserServer(s)
	f.write(filepath.Join(f.dir, "outputs.json"), `{"cluster_name":{"value":"clanker-test-env"},`+
		`"cluster_endpoint":{"value":"`+s.URL+`"},`+
		`"cluster_certificate_authority_data":{"value":"`+s.CAData()+`"}}`)
	s.OnDelete = stepOrder(t, f)
	if err := destroyAWS(context.Background(), f.options(), io.Discard); err != nil {
		t.Fatal(err)
	}
	if s.Has(claimPod) || s.Has(envoyService) {
		t.Errorf("the cluster still has %q", s.Paths())
	}
	checkEKSTokens(t, s)
	order, _, _, _ := destroyOrder(f.calls())
	want := []string{"50-app", "40-platform", "30-data", "20-cluster", "10-network",
		"00-bootstrap"}
	if !slices.Equal(order, want) {
		t.Errorf("destroyed %q, want %q", order, want)
	}
}
