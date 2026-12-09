package ownsettings_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/smithy-go"

	"github.com/statik/site-reliability-clanker/internal/ownsettings"
	"github.com/statik/site-reliability-clanker/internal/setup/awstest"
)

// A setting on AWS is a standard SecureString below the path, with the key of the settings,
// which replaces the value before.
func TestPutWritesASecureStringWithTheKeyOfTheSettings(t *testing.T) {
	account := &awstest.Account{Parameters: map[string]string{
		path + "/" + ownsettings.SlackBotToken: ownsettings.Placeholder}}
	writer := parameters(t, account)
	if err := writer.Put(t.Context(), ownsettings.SlackBotToken, botToken); err != nil {
		t.Fatal(err)
	}
	calls := account.Calls("ssm PutParameter")
	if len(calls) != 1 {
		t.Fatalf("%d writes, want 1", len(calls))
	}
	params := calls[0].Params
	for name, want := range map[string]string{
		"Name": path + "/CLANKER_SLACK_BOT_TOKEN", "Value": botToken, "Type": "SecureString",
		"KeyId": keyAlias, "Overwrite": "true", "Tier": "Standard",
	} {
		if got := params.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if got := account.Parameters[path+"/CLANKER_SLACK_BOT_TOKEN"]; got != botToken {
		t.Errorf("the parameter holds %q", got)
	}
}

// Clear writes the placeholder back, and deletes no parameter: the home stack owns it.
func TestClearWritesThePlaceholderBack(t *testing.T) {
	account := &awstest.Account{Parameters: map[string]string{
		path + "/" + ownsettings.SlackAppToken: "xapp-1-A1-2-abc"}}
	writer := parameters(t, account)
	if err := writer.Clear(t.Context(), ownsettings.SlackAppToken); err != nil {
		t.Fatal(err)
	}
	parameter := path + "/" + ownsettings.SlackAppToken
	if got := account.Parameters[parameter]; got != ownsettings.Placeholder {
		t.Errorf("the parameter holds %q, want the placeholder", got)
	}
	if calls := account.Calls(); len(calls) != 1 || calls[0].Operation != "ssm PutParameter" {
		t.Errorf("calls %+v, want one PutParameter", calls)
	}
}

// A refused write names the rights and the installer. The answer of AWS can repeat the
// value, and the error does not.
func TestAFailedWriteOnAWSSaysWhatToCheckAndHidesTheValue(t *testing.T) {
	account := &awstest.Account{}
	writer := parameters(t, account)
	account.Fail("ssm PutParameter", awstest.Error{Code: "AccessDeniedException",
		Message: "not authorized to write " + botToken})
	err := writer.Put(t.Context(), ownsettings.SlackBotToken, botToken)
	var answer smithy.APIError
	if !errors.As(err, &answer) || answer.ErrorCode() != "AccessDeniedException" {
		t.Fatalf("Put() = %v, want the refusal of AWS", err)
	}
	if strings.Contains(err.Error(), botToken) || !strings.Contains(err.Error(),
		"needs ssm:PutParameter on the parameter and kms:Encrypt") {
		t.Errorf("Put() = %v", err)
	}
	if !strings.Contains(err.Error(), "write the parameter "+path+"/CLANKER_SLACK_BOT_TOKEN") {
		t.Errorf("the error names no parameter: %v", err)
	}
}

// A write without an answer says to check the network.
func TestAWriteWithoutAnAnswerSaysToCheckTheNetwork(t *testing.T) {
	writer := parameters(t, &awstest.Account{})
	writer.API = ssmUnreachable(t)
	err := writer.Put(t.Context(), ownsettings.SlackChannel, "C0123456789")
	if err == nil || !strings.Contains(err.Error(), "No answer came from Systems Manager") {
		t.Errorf("Put() = %v", err)
	}
}

func TestAWriterOnAWSNeedsAPathAndAKey(t *testing.T) {
	account := &awstest.Account{}
	base := parameters(t, account)
	for _, c := range []struct {
		writer ownsettings.Parameters
		says   string
	}{
		{ownsettings.Parameters{API: base.API, Path: "", KeyID: keyAlias}, "path"},
		{ownsettings.Parameters{API: base.API, Path: "/", KeyID: keyAlias}, "path"},
		{ownsettings.Parameters{API: base.API, Path: "src/test", KeyID: keyAlias}, "path"},
		{ownsettings.Parameters{API: base.API, Path: path}, "names no key"},
	} {
		for _, err := range []error{
			c.writer.Put(t.Context(), ownsettings.SlackChannel, "C0123456789"),
			c.writer.Clear(t.Context(), ownsettings.SlackChannel),
		} {
			if err == nil || !strings.Contains(err.Error(), c.says) {
				t.Errorf("%+v: %v, want %q", c.writer, err, c.says)
			}
		}
	}
	if calls := account.Calls(); len(calls) != 0 {
		t.Errorf("calls %+v", calls)
	}
}

// ssmUnreachable returns a client of Systems Manager at a closed port of this machine, which
// tries once.
func ssmUnreachable(t *testing.T) *ssm.Client {
	t.Helper()
	return ssm.New(ssm.Options{Region: "us-west-2", BaseEndpoint: aws.String("http://127.0.0.1:9"),
		RetryMaxAttempts: 1,
		Credentials:      credentials.NewStaticCredentialsProvider("AKIDCORE", "secret", "")})
}
