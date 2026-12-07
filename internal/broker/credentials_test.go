package broker_test

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/broker"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
)

func exampleCredential() broker.Credential {
	expires := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	return broker.Credential{GrantID: "grant-1", KubeConfig: "text-of-a-kubeconfig",
		AWS: &jobspec.AWSSession{AccessKeyID: "ASIAEXAMPLE", SecretAccessKey: "aws-secret",
			SessionToken: "aws-token", Expires: expires},
		GCP: &jobspec.GCPToken{AccessToken: "ya29.example-secret",
			ServiceAccount: "planner@project.example", Expires: expires},
		Mechanism: "a test"}
}

func TestIntoCopiesTheKubeconfigTheAWSSessionAndTheGoogleToken(t *testing.T) {
	cred := exampleCredential()
	spec := jobspec.Spec{Kind: jobspec.KindPlan, Env: "prod"}
	cred.Into(&spec)
	if spec.KubeConfig != cred.KubeConfig || spec.AWS != cred.AWS || spec.GCP != cred.GCP {
		t.Errorf("spec = %+v, want the three credentials of %+v", spec, cred)
	}
	if spec.Kind != jobspec.KindPlan || spec.Env != "prod" {
		t.Errorf("Into changed other fields: %+v", spec)
	}
	broker.Credential{}.Into(&spec)
	if spec.KubeConfig != "" || spec.AWS != nil || spec.GCP != nil {
		t.Errorf("an empty credential left %+v in the spec", spec)
	}
}

func TestACredentialPrintsWithoutItsSecrets(t *testing.T) {
	cred := exampleCredential()
	var text, jsonLog bytes.Buffer
	slog.New(slog.NewTextHandler(&text, nil)).Info("credential", "credential", cred)
	slog.New(slog.NewJSONHandler(&jsonLog, nil)).Info("credential", "credential", cred)
	forms := []string{fmt.Sprintf("%v", cred), fmt.Sprintf("%+v", cred),
		fmt.Sprintf("%#v", cred), fmt.Errorf("failed: %v", cred).Error(), text.String(),
		jsonLog.String()}
	for i, form := range forms {
		for _, secret := range []string{"ya29.example-secret", "aws-secret", "aws-token",
			"text-of-a-kubeconfig"} {
			if strings.Contains(form, secret) {
				t.Errorf("form %d holds %q: %s", i, secret, form)
			}
		}
	}
}
