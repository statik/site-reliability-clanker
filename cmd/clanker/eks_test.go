package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// isolateAWS gives the AWS SDK an empty configuration: no file of the person, no
// credentials in the environment, no instance metadata and no endpoint override.
func isolateAWS(t *testing.T) {
	t.Helper()
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CONFIG_FILE", empty)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", empty)
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	for _, name := range []string{"AWS_PROFILE", "AWS_DEFAULT_PROFILE", "AWS_ACCESS_KEY_ID",
		"AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_REGION", "AWS_DEFAULT_REGION",
		"AWS_ENDPOINT_URL", "AWS_ENDPOINT_URL_STS", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI",
		"AWS_CONTAINER_CREDENTIALS_FULL_URI", "AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_ROLE_ARN",
		"KUBERNETES_EXEC_INFO"} {
		t.Setenv(name, "")
	}
}

func TestEKSTokenPrintsTheExecCredentialOfTheKeysOfTheJob(t *testing.T) {
	isolateAWS(t)
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIAFIXTURE000000001")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "fixture-secret")
	t.Setenv("AWS_SESSION_TOKEN", "fixture-session-token")
	t.Setenv("KUBERNETES_EXEC_INFO", `{"kind":"ExecCredential",`+
		`"apiVersion":"client.authentication.k8s.io/v1","spec":{"interactive":false}}`)
	var out bytes.Buffer
	before := time.Now().UTC().Truncate(time.Second)
	err := runEKS(context.Background(), []string{"token", "--cluster", "clanker-test-env",
		"--region", "us-west-2"}, &out)
	if err != nil {
		t.Fatal(err)
	}
	var credential struct {
		APIVersion string `json:"apiVersion"`
		Status     struct {
			ExpirationTimestamp time.Time `json:"expirationTimestamp"`
			Token               string    `json:"token"`
		} `json:"status"`
	}
	if err := json.Unmarshal(out.Bytes(), &credential); err != nil {
		t.Fatalf("standard output is not one ExecCredential: %v: %s", err, out.String())
	}
	if credential.APIVersion != "client.authentication.k8s.io/v1" {
		t.Errorf("apiVersion = %q, want the version of KUBERNETES_EXEC_INFO", credential.APIVersion)
	}
	expires := credential.Status.ExpirationTimestamp
	if expires.Before(before.Add(14*time.Minute)) ||
		expires.After(time.Now().Add(14*time.Minute+time.Second)) {
		t.Errorf("the token expires at %s, want 14 minutes after %s", expires, before)
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(credential.Status.Token,
		"k8s-aws-v1."))
	if err != nil {
		t.Fatalf("the token is not a token of EKS: %v", err)
	}
	presigned, err := url.Parse(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	query := presigned.Query()
	if presigned.Host != "sts.us-west-2.amazonaws.com" ||
		!strings.HasPrefix(query.Get("X-Amz-Credential"), "AKIAFIXTURE000000001/") ||
		query.Get("X-Amz-Security-Token") != "fixture-session-token" {
		t.Errorf("the token is not signed with the keys of the environment for us-west-2: %s",
			presigned)
	}
}

// The installer gives the jobs of a profile AWS_PROFILE and empty keys (jobEnvironment).
func TestEKSTokenSignsWithTheProfileOfTheInstaller(t *testing.T) {
	isolateAWS(t)
	credentials := filepath.Join(t.TempDir(), "credentials")
	if err := os.WriteFile(credentials, []byte("[fixture]\n"+
		"aws_access_key_id = AKIAFIXTUREPROFILE01\naws_secret_access_key = fixture-secret\n"),
		0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", credentials)
	t.Setenv("AWS_PROFILE", "fixture")
	var out bytes.Buffer
	err := runEKS(context.Background(), []string{"token", "--cluster", "clanker-test-env",
		"--region", "eu-west-1"}, &out)
	if err != nil {
		t.Fatal(err)
	}
	var credential struct {
		Status struct {
			Token string `json:"token"`
		} `json:"status"`
	}
	if err := json.Unmarshal(out.Bytes(), &credential); err != nil {
		t.Fatal(err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(credential.Status.Token,
		"k8s-aws-v1."))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "X-Amz-Credential=AKIAFIXTUREPROFILE01%2F") {
		t.Errorf("the token is not signed with the key of the profile: %s", raw)
	}
}

func TestEKSTokenWithoutCredentialsFailsAndPrintsNothing(t *testing.T) {
	isolateAWS(t)
	var out bytes.Buffer
	err := runEKS(context.Background(), []string{"token", "--cluster", "clanker-test-env",
		"--region", "us-west-2"}, &out)
	if err == nil || !strings.Contains(err.Error(),
		"get AWS credentials for the token of the EKS cluster clanker-test-env") ||
		!strings.Contains(err.Error(), "AWS_ACCESS_KEY_ID") {
		t.Fatalf("error = %v, want one that says the credentials are missing and where to "+
			"give them", err)
	}
	if out.Len() > 0 {
		t.Fatalf("printed %q, want nothing", out.String())
	}
}

func TestEKSTokenNeedsTheClusterAndTheRegion(t *testing.T) {
	isolateAWS(t)
	for _, args := range [][]string{
		nil,
		{"get-token", "--cluster", "clanker-test-env", "--region", "us-west-2"},
		{"token", "--cluster", "clanker-test-env"},
		{"token", "--region", "us-west-2"},
		{"token", "--cluster", "clanker-test-env", "--region", "us-west-2", "extra"},
	} {
		var out bytes.Buffer
		err := runEKS(context.Background(), args, &out)
		if err == nil || err.Error() != eksUsage || out.Len() > 0 {
			t.Errorf("%v: printed %q, error %v; want the usage", args, out.String(), err)
		}
	}
	t.Setenv("KUBERNETES_EXEC_INFO", `{"apiVersion":"client.authentication.k8s.io/v1alpha1"}`)
	err := runEKS(context.Background(), []string{"token", "--cluster", "clanker-test-env",
		"--region", "us-west-2"}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "v1alpha1") {
		t.Errorf("error = %v, want a refusal of the version v1alpha1", err)
	}
}
