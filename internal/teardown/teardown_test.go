package teardown_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/teardown"
	"github.com/statik/site-reliability-clanker/internal/teardown/kubetest"
)

const (
	namespace = "jupyterhub"
	claimName = "jupyterhub-shared"
	timeout   = 2 * time.Second
)

var claim = teardown.Claim{Namespace: namespace, Name: claimName}

// start starts a fake API server with a token and returns a client of it.
func start(t *testing.T) (*kubetest.Server, *teardown.Client) {
	t.Helper()
	s := kubetest.Start(t)
	s.Token = "test-token"
	c, err := teardown.FromKubeconfig(s.Kubeconfig())
	if err != nil {
		t.Fatal(err)
	}
	c.Poll = time.Millisecond
	return s, c
}

func podPath(name string) string { return "/api/v1/namespaces/" + namespace + "/pods/" + name }

// The pods of #191: the server of a JupyterHub user, which no controller owns, the pod of
// a Job, as Posit Connect starts for content, and the pod of a Deployment.
func addAppPods(s *kubetest.Server) {
	s.Add(kubetest.Pod(namespace, "jupyter-1", claimName, nil))
	s.Add(kubetest.Controller("Job", namespace, "content", nil))
	s.Add(kubetest.Pod(namespace, "content-x1", claimName,
		&kubetest.Owner{APIVersion: "batch/v1", Kind: "Job", Name: "content"}))
	s.Add(kubetest.Controller("Deployment", namespace, "workspace", nil))
	s.Add(kubetest.Controller("ReplicaSet", namespace, "workspace-5c9", &kubetest.Owner{
		APIVersion: "apps/v1", Kind: "Deployment", Name: "workspace"}))
	s.Add(kubetest.Pod(namespace, "workspace-5c9-a", claimName,
		&kubetest.Owner{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "workspace-5c9"}))
}

func TestReleaseClaimDeletesThePodsThatMountItAndTheirControllers(t *testing.T) {
	s, c := start(t)
	addAppPods(s)
	s.Add(kubetest.Pod(namespace, "hub-1", "", nil))
	s.Add(kubetest.Pod(namespace, "other-1", "other-claim", nil))
	var log bytes.Buffer
	if err := c.ReleaseClaim(context.Background(), claim, timeout, &log); err != nil {
		t.Fatal(err)
	}
	checkDeleted(t, s, podPath("jupyter-1"), "/apis/batch/v1/namespaces/"+namespace+
		"/jobs/content", "/apis/apps/v1/namespaces/"+namespace+"/deployments/workspace")
	checkGone(t, s, "jupyter-", "content", "workspace")
	if !s.Has(podPath("hub-1")) || !s.Has(podPath("other-1")) {
		t.Errorf("a pod that does not mount the claim was deleted: %q", s.Paths())
	}
	if !strings.Contains(log.String(), "No pod mounts the claim jupyterhub/jupyterhub-shared now") {
		t.Errorf("the log does not say that the claim is free:\n%s", log.String())
	}
}

// checkDeleted checks that the server got a DELETE of each path.
func checkDeleted(t *testing.T, s *kubetest.Server, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if !slices.Contains(s.Requests(), "DELETE "+path) {
			t.Errorf("%s was not deleted; requests:\n%s", path, strings.Join(s.Requests(), "\n"))
		}
	}
}

// checkGone checks that no object has a path with one of the parts.
func checkGone(t *testing.T, s *kubetest.Server, parts ...string) {
	t.Helper()
	for _, path := range s.Paths() {
		if slices.ContainsFunc(parts, func(part string) bool {
			return strings.Contains(path, part)
		}) {
			t.Errorf("%s is left", path)
		}
	}
}

// A pod alone comes back while its ReplicaSet lives, so the wait would end only at the
// timeout. The release deletes the Deployment, which takes the ReplicaSet with it.
func TestReleaseClaimDeletesTheTopControllerSoThatNoPodComesBack(t *testing.T) {
	s, c := start(t)
	addAppPods(s)
	if err := c.ReleaseClaim(context.Background(), claim, timeout, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	for _, request := range s.Requests() {
		if strings.HasPrefix(request, "DELETE") && strings.Contains(request, "/replicasets/") {
			t.Errorf("the release deleted the ReplicaSet and not its Deployment: %s", request)
		}
	}
}

func TestReleaseClaimNamesEachPodThatStillMountsTheClaimAfterTheTimeout(t *testing.T) {
	s, c := start(t)
	path, object := kubetest.Pod(namespace, "jupyter-2", claimName, nil)
	s.Add(path, kubetest.Stuck(object))
	err := c.ReleaseClaim(context.Background(), claim, 50*time.Millisecond, &bytes.Buffer{})
	if err == nil {
		t.Fatal("no error, want the pod that still mounts the claim")
	}
	for _, want := range []string{"pods still mount the claim jupyterhub/jupyterhub-shared",
		"jupyter-2 (Running on node node-1, deleted at "} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want %q", err, want)
		}
	}
}

func TestReleaseClaimWithNoPodDeletesNothing(t *testing.T) {
	s, c := start(t)
	s.Add(kubetest.Pod(namespace, "hub-1", "", nil))
	var log bytes.Buffer
	if err := c.ReleaseClaim(context.Background(), claim, timeout, &log); err != nil {
		t.Fatal(err)
	}
	for _, request := range s.Requests() {
		if strings.HasPrefix(request, "DELETE") {
			t.Errorf("deleted with no pod on the claim: %s", request)
		}
	}
	if !strings.Contains(log.String(), "No pod mounts the claim jupyterhub/jupyterhub-shared.") {
		t.Errorf("log = %q", log.String())
	}
}

// A namespace that is gone has no pod: a second run of a destroy passes.
func TestReleaseClaimOfANamespaceThatIsGonePasses(t *testing.T) {
	_, c := start(t)
	gone := teardown.Claim{Namespace: "gone", Name: "gone-shared"}
	if err := c.ReleaseClaim(context.Background(), gone, timeout, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
}

func TestReleaseClaimsReleasesEachClaimOfThePlatform(t *testing.T) {
	s, c := start(t)
	addAppPods(s)
	s.Add(kubetest.Claim(namespace, claimName, map[string]string{"clanker_layer": "40-platform"}))
	s.Add(kubetest.Claim("coder", "coder-shared", map[string]string{"clanker_layer": "40-platform"}))
	s.Add(kubetest.Pod("coder", "coder-shell", "coder-shared", nil))
	s.Add(kubetest.Claim("clanker-data", "postgres", map[string]string{"clanker_layer": "30-data"}))
	s.Add(kubetest.Pod("clanker-data", "postgres-0", "postgres", nil))
	claims, err := c.PlatformClaims(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []teardown.Claim{{Namespace: "coder", Name: "coder-shared"}, claim}
	if !slices.Equal(claims, want) {
		t.Fatalf("claims = %v, want %v", claims, want)
	}
	if err := c.ReleaseClaims(context.Background(), timeout, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if s.Has(podPath("jupyter-1")) || s.Has("/api/v1/namespaces/coder/pods/coder-shell") {
		t.Errorf("a pod on a claim of the platform is left: %q", s.Paths())
	}
	if !s.Has("/api/v1/namespaces/clanker-data/pods/postgres-0") {
		t.Error("the pod of a claim of another layer was deleted")
	}
}

func TestDeleteLoadBalancersWaitsUntilEachServiceOfTypeLoadBalancerIsGone(t *testing.T) {
	s, c := start(t)
	s.Add(kubetest.Service("envoy-gateway-system", "clanker-envoy", "LoadBalancer"))
	s.Add(kubetest.Service("jupyterhub", "proxy-public", "ClusterIP"))
	s.Add(kubetest.Service("coder", "coder", "NodePort"))
	var log bytes.Buffer
	if err := c.ReleaseCloudResources(context.Background(), timeout, &log); err != nil {
		t.Fatal(err)
	}
	if s.Has("/api/v1/namespaces/envoy-gateway-system/services/clanker-envoy") {
		t.Error("the Service of type LoadBalancer is left")
	}
	if !s.Has("/api/v1/namespaces/jupyterhub/services/proxy-public") ||
		!s.Has("/api/v1/namespaces/coder/services/coder") {
		t.Error("a Service of another type was deleted")
	}
	if !strings.Contains(log.String(), "Deleted the Services of type LoadBalancer "+
		"envoy-gateway-system/clanker-envoy") {
		t.Errorf("log = %q", log.String())
	}
}

func TestDeleteLoadBalancersNamesTheServicesThatStay(t *testing.T) {
	s, c := start(t)
	path, object := kubetest.Service("envoy-gateway-system", "clanker-envoy", "LoadBalancer")
	s.Add(path, kubetest.Stuck(object))
	err := c.DeleteLoadBalancers(context.Background(), 50*time.Millisecond, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "the Services "+
		"envoy-gateway-system/clanker-envoy are still there") {
		t.Fatalf("error = %v, want the Service that stays", err)
	}
}

func TestWaitVolumesWaitsForTheReleasedVolumesWithThePolicyDelete(t *testing.T) {
	s, c := start(t)
	s.Add(kubetest.Volume("pvc-released", "Delete", "Released", "jupyterhub", claimName))
	s.Add(kubetest.Volume("pvc-orphan", "Delete", "Bound", "coder", "coder-shared"))
	s.Add(kubetest.Volume("clanker-shared", "Retain", "Released", "jupyterhub", "old"))
	s.Add(kubetest.Volume("pvc-postgres", "Delete", "Bound", "clanker-data", "postgres"))
	s.Add(kubetest.Claim("clanker-data", "postgres", nil))
	waited := make(chan error, 1)
	go func() { waited <- c.WaitVolumes(context.Background(), timeout, &bytes.Buffer{}) }()
	// The claim of pvc-orphan is gone while the volume still says Bound: the wait holds
	// until the volume goes.
	waitGone(t, s, "/api/v1/persistentvolumes/pvc-released")
	select {
	case err := <-waited:
		t.Fatalf("the wait ended with %v while pvc-orphan has no claim", err)
	case <-time.After(20 * time.Millisecond):
	}
	path, object := kubetest.Volume("pvc-orphan", "Delete", "Released", "coder", "coder-shared")
	s.Add(path, object)
	if err := <-waited; err != nil {
		t.Fatal(err)
	}
	if !s.Has("/api/v1/persistentvolumes/clanker-shared") ||
		!s.Has("/api/v1/persistentvolumes/pvc-postgres") {
		t.Error("a volume that is not released was deleted")
	}
}

// waitGone waits up to a second until the object at path is gone.
func waitGone(t *testing.T, s *kubetest.Server, path string) {
	t.Helper()
	deadline := time.After(time.Second)
	for s.Has(path) {
		select {
		case <-deadline:
			t.Fatalf("%s never went", path)
		case <-time.After(time.Millisecond):
		}
	}
}

func TestWaitVolumesNamesTheVolumesThatTheDriverDoesNotDelete(t *testing.T) {
	s, c := start(t)
	path, object := kubetest.Volume("pvc-1", "Delete", "Failed", "jupyterhub", claimName)
	object["status"].(map[string]any)["message"] = "access point not deleted"
	s.Add(path, object)
	err := c.WaitVolumes(context.Background(), 50*time.Millisecond, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "pvc-1 (Failed, claim "+
		"jupyterhub/jupyterhub-shared: access point not deleted)") {
		t.Fatalf("error = %v, want the volume and its message", err)
	}
}

func TestTheClientSendsTheTokenAndReportsTheMessageOfARefusal(t *testing.T) {
	s, _ := start(t)
	c, err := teardown.ForEKS(s.URL, s.CAData(), func(context.Context) (string, error) {
		return "wrong-token", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.PlatformClaims(context.Background())
	if err == nil || !strings.Contains(err.Error(), "401 Unauthorized: Unauthorized") {
		t.Fatalf("error = %v, want the refusal and its message", err)
	}
}

func TestFromKubeconfigReadsAClientCertificate(t *testing.T) {
	s := kubetest.Start(t)
	cert, key := clientCertificate(t)
	config := "apiVersion: v1\nkind: Config\ncurrent-context: admin\n" +
		"clusters:\n- name: kind\n  cluster:\n    server: " + s.URL +
		"\n    certificate-authority-data: " + s.CAData() +
		"\ncontexts:\n- name: admin\n  context: {cluster: kind, user: admin}\n" +
		"users:\n- name: admin\n  user:\n    client-certificate-data: " + cert +
		"\n    client-key-data: " + key + "\n"
	c, err := teardown.FromKubeconfig([]byte(config))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.PlatformClaims(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestFromKubeconfigRefusesWhatItCannotRead(t *testing.T) {
	s := kubetest.Start(t)
	cluster := "clusters:\n- name: c\n  cluster: {server: " + s.URL +
		", certificate-authority-data: " + s.CAData() + "}\n"
	context := "contexts:\n- name: x\n  context: {cluster: c, user: u}\ncurrent-context: x\n"
	cases := map[string]struct{ config, want string }{
		"an exec plugin": {cluster + context + "users:\n- name: u\n  user:\n    exec: " +
			"{command: clanker}\n", "has no token and no client-certificate-data"},
		"no such context": {cluster + "contexts: []\ncurrent-context: x\n",
			`has no context "x"`},
		"no such user": {cluster + context + "users: []\n", "has no user u"},
		"no CA": {strings.Replace(cluster, s.CAData(), `""`, 1) + context,
			"has no certificate-authority-data"},
		"a server that is not https": {strings.Replace(cluster, "https://", "http://", 1) +
			context + "users:\n- name: u\n  user: {token: t}\n", "is not an https URL"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := teardown.FromKubeconfig([]byte(c.config))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want %q", err, c.want)
			}
		})
	}
}

// clientCertificate returns a certificate and its key, each PEM in base64.
func clientCertificate(t *testing.T) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1),
		Subject:   pkix.Name{CommonName: "kubernetes-admin"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	encode := func(kind string, der []byte) string {
		return base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: kind,
			Bytes: der}))
	}
	return encode("CERTIFICATE", der), encode("EC PRIVATE KEY", keyDER)
}
