package ekstoken

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
)

const (
	keyID   = "AKIAFIXTURE000000001"
	secret  = "fixture-secret"
	session = "fixture-session-token"
	cluster = "clanker-test-env"
)

func fixtureConfig(region string) aws.Config {
	return aws.Config{Region: region,
		Credentials: credentials.NewStaticCredentialsProvider(keyID, secret, session)}
}

// allowedParameters are the query parameters that EKS takes in a token, from
// pkg/token/token.go of aws-iam-authenticator. It refuses a token with any other one.
var allowedParameters = []string{"action", "version", "x-amz-algorithm", "x-amz-credential",
	"x-amz-date", "x-amz-expires", "x-amz-security-token", "x-amz-signature",
	"x-amz-signedheaders"}

// presignedURL decodes a token as EKS does.
func presignedURL(t *testing.T, token string) *url.URL {
	t.Helper()
	encoded, found := strings.CutPrefix(token, Prefix)
	if !found {
		t.Fatalf("the token %q does not start with %s", token, Prefix)
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("the token is not base64url without padding: %v", err)
	}
	presigned, err := url.Parse(string(raw))
	if err != nil {
		t.Fatalf("the token is not a URL: %v", err)
	}
	return presigned
}

// queryOf returns the one value of each query parameter, and fails on a parameter that EKS
// refuses: one outside the allowed list, one given twice or one with two values.
func queryOf(t *testing.T, presigned *url.URL) map[string]string {
	t.Helper()
	values, err := url.ParseQuery(presigned.RawQuery)
	if err != nil {
		t.Fatalf("the query of the token cannot be read: %v", err)
	}
	query := map[string]string{}
	for key, list := range values {
		lower := strings.ToLower(key)
		if !slices.Contains(allowedParameters, lower) {
			t.Errorf("EKS refuses the query parameter %q", key)
		}
		if _, twice := query[lower]; twice || len(list) != 1 {
			t.Errorf("EKS refuses the parameter %q: it must have one value", key)
		}
		query[lower] = list[0]
	}
	return query
}

func TestTheTokenIsAPresignedGetCallerIdentityThatEKSTakes(t *testing.T) {
	before := time.Now().UTC().Add(-time.Second)
	token, err := Token(context.Background(), fixtureConfig("eu-west-1"), cluster)
	if err != nil {
		t.Fatal(err)
	}
	after := time.Now().UTC().Add(time.Second)
	presigned := presignedURL(t, token)
	if presigned.Scheme != "https" || presigned.Host != "sts.eu-west-1.amazonaws.com" ||
		presigned.Path != "/" {
		t.Fatalf("the presigned URL is %s, want https://sts.eu-west-1.amazonaws.com/", presigned)
	}
	query := queryOf(t, presigned)
	want := map[string]string{"action": "GetCallerIdentity", "version": "2011-06-15",
		"x-amz-algorithm": "AWS4-HMAC-SHA256", "x-amz-expires": "60",
		"x-amz-signedheaders": "host;x-k8s-aws-id", "x-amz-security-token": session}
	for key, value := range want {
		if query[key] != value {
			t.Errorf("%s = %q, want %q", key, query[key], value)
		}
	}
	signed, err := time.Parse("20060102T150405Z", query["x-amz-date"])
	if err != nil || signed.Before(before.Truncate(time.Second)) || signed.After(after) {
		t.Errorf("X-Amz-Date = %q, want the time of the call", query["x-amz-date"])
	}
	scope := keyID + "/" + signed.Format("20060102") + "/eu-west-1/sts/aws4_request"
	if query["x-amz-credential"] != scope {
		t.Errorf("X-Amz-Credential = %q, want %q", query["x-amz-credential"], scope)
	}
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(query["x-amz-signature"]) {
		t.Errorf("X-Amz-Signature = %q, want a SHA-256 in hex", query["x-amz-signature"])
	}
}

// canonicalQuery is the query of a SigV4 canonical request, without the signature.
func canonicalQuery(presigned *url.URL) string {
	values := presigned.Query()
	values.Del("X-Amz-Signature")
	pairs := []string{}
	for key, list := range values {
		for _, value := range list {
			pairs = append(pairs, escape(key)+"="+escape(value))
		}
	}
	slices.Sort(pairs)
	return strings.Join(pairs, "&")
}

func escape(text string) string {
	return strings.ReplaceAll(url.QueryEscape(text), "+", "%20")
}

func mac(key []byte, text string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(text))
	return h.Sum(nil)
}

// signature computes the SigV4 signature of the presigned GET that EKS sends to STS with
// the header of the cluster, as STS checks it, with the secret key of the fixture.
func signature(presigned *url.URL, clusterValue string) string {
	query := presigned.Query()
	date := query.Get("X-Amz-Date")
	credential := strings.Split(query.Get("X-Amz-Credential"), "/")
	emptyBody := sha256.Sum256(nil)
	request := strings.Join([]string{"GET", "/", canonicalQuery(presigned),
		"host:" + presigned.Host + "\n" + ClusterHeader + ":" + clusterValue + "\n",
		query.Get("X-Amz-SignedHeaders"), hex.EncodeToString(emptyBody[:])}, "\n")
	requestHash := sha256.Sum256([]byte(request))
	scope := strings.Join(credential[1:], "/")
	toSign := "AWS4-HMAC-SHA256\n" + date + "\n" + scope + "\n" + hex.EncodeToString(requestHash[:])
	key := mac([]byte("AWS4"+secret), credential[1])
	for _, part := range credential[2:] {
		key = mac(key, part)
	}
	return hex.EncodeToString(mac(key, toSign))
}

func TestTheSignatureCoversTheClusterAndTheQuery(t *testing.T) {
	token, err := Token(context.Background(), fixtureConfig("us-west-2"), cluster)
	if err != nil {
		t.Fatal(err)
	}
	presigned := presignedURL(t, token)
	got := presigned.Query().Get("X-Amz-Signature")
	if want := signature(presigned, cluster); got != want {
		t.Fatalf("STS would refuse the token: signature %s, want %s", got, want)
	}
	if signature(presigned, "clanker-other-env") == got {
		t.Fatal("the token works for another cluster: the cluster header is not signed")
	}
}

func TestATokenNeedsAClusterARegionAndCredentials(t *testing.T) {
	refused := aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{}, errors.New("no EC2 IMDS role found")
	})
	for _, c := range []struct {
		name    string
		cfg     aws.Config
		cluster string
		want    string
	}{
		{"no cluster", fixtureConfig("us-east-1"), "", "name the EKS cluster"},
		{"no region", fixtureConfig(""), cluster, "name the region of the EKS cluster " + cluster},
		{"no provider", aws.Config{Region: "us-east-1"}, cluster, "needs AWS credentials"},
		{"no credentials", aws.Config{Region: "us-east-1", Credentials: refused}, cluster,
			"get AWS credentials for the token of the EKS cluster " + cluster +
				": no EC2 IMDS role found"},
	} {
		token, err := Token(context.Background(), c.cfg, c.cluster)
		if err == nil || !strings.Contains(err.Error(), c.want) || token != "" {
			t.Errorf("%s: token %q, error %v; want no token and %q", c.name, token, err, c.want)
		}
	}
}

func TestTheClientChoosesTheVersionOfTheExecCredential(t *testing.T) {
	for _, c := range []struct {
		info, want string
	}{
		{"", VersionV1Beta1},
		{`{"kind":"ExecCredential","apiVersion":"client.authentication.k8s.io/v1beta1",` +
			`"spec":{"interactive":false}}`, VersionV1Beta1},
		{`{"kind":"ExecCredential","apiVersion":"client.authentication.k8s.io/v1",` +
			`"spec":{"interactive":false}}`, VersionV1},
	} {
		if got, err := APIVersion(c.info); err != nil || got != c.want {
			t.Errorf("APIVersion(%q) = %q, %v; want %q", c.info, got, err, c.want)
		}
	}
	for _, c := range []struct {
		info, want string
	}{
		{"{not json", "KUBERNETES_EXEC_INFO is not JSON"},
		{`{"apiVersion":"client.authentication.k8s.io/v1alpha1"}`,
			`asks for the ExecCredential version "client.authentication.k8s.io/v1alpha1"`},
		{`{"kind":"ExecCredential"}`, `asks for the ExecCredential version ""`},
	} {
		if got, err := APIVersion(c.info); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("APIVersion(%q) = %q, %v; want the error %q", c.info, got, err, c.want)
		}
	}
}

func TestTheExecCredentialHoldsTheTokenUntilItExpires(t *testing.T) {
	expires := time.Date(2026, 12, 2, 9, 14, 30, 500, time.FixedZone("test", 3600))
	text, err := ExecCredential(VersionV1, "k8s-aws-v1.fixture", expires)
	if err != nil {
		t.Fatal(err)
	}
	var credential struct {
		Kind       string         `json:"kind"`
		APIVersion string         `json:"apiVersion"`
		Spec       map[string]any `json:"spec"`
		Status     struct {
			ExpirationTimestamp string `json:"expirationTimestamp"`
			Token               string `json:"token"`
		} `json:"status"`
	}
	if err := json.Unmarshal(text, &credential); err != nil {
		t.Fatalf("the ExecCredential is not JSON: %v: %s", err, text)
	}
	if credential.Kind != "ExecCredential" || credential.APIVersion != VersionV1 ||
		credential.Spec == nil || credential.Status.Token != "k8s-aws-v1.fixture" ||
		credential.Status.ExpirationTimestamp != "2026-12-02T08:14:30Z" {
		t.Fatalf("ExecCredential = %s", text)
	}
}
