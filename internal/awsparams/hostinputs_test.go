package awsparams

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/aws/smithy-go"
)

// fakeWriter records the writes of parameters and answers with err.
type fakeWriter struct {
	puts    []*ssm.PutParameterInput
	deletes []*ssm.DeleteParameterInput
	err     error
}

func (f *fakeWriter) PutParameter(_ context.Context, in *ssm.PutParameterInput,
	_ ...func(*ssm.Options)) (*ssm.PutParameterOutput, error) {
	f.puts = append(f.puts, in)
	return &ssm.PutParameterOutput{}, f.err
}

func (f *fakeWriter) DeleteParameter(_ context.Context, in *ssm.DeleteParameterInput,
	_ ...func(*ssm.Options)) (*ssm.DeleteParameterOutput, error) {
	f.deletes = append(f.deletes, in)
	return &ssm.DeleteParameterOutput{}, f.err
}

const licenceParameter = "/clanker-host/test-env/connect-vm/inputs/license-file"

// An input of a host pack is a standard SecureString with the key of the settings of the
// core, which replaces the value before.
func TestAnInputOfAHostIsASecureStringWithTheKeyOfTheCore(t *testing.T) {
	writer := &fakeWriter{}
	hosts := HostInputs{API: writer, KeyID: SettingsKey("test-env")}
	if err := hosts.Put(context.Background(), licenceParameter, "licence text"); err != nil {
		t.Fatal(err)
	}
	put := writer.puts[0]
	if aws.ToString(put.Name) != licenceParameter || aws.ToString(put.Value) != "licence text" ||
		put.Type != types.ParameterTypeSecureString ||
		aws.ToString(put.KeyId) != "alias/clanker-test-env-settings" ||
		!aws.ToBool(put.Overwrite) || put.Tier != types.ParameterTierStandard {
		t.Errorf("PutParameter(%+v)", put)
	}
}

// The core writes no other parameter, also not the settings of the core.
func TestTheCoreWritesOnlyTheInputsOfTheHosts(t *testing.T) {
	writer := &fakeWriter{}
	hosts := HostInputs{API: writer, KeyID: "alias/clanker-test-env-settings"}
	for _, name := range []string{"/src/test-env/CLANKER_SIGNING_KEY",
		"/clanker-host/test-env/connect-vm/database-password",
		"/clanker-host/test-env/connect-vm/inputs/../database-password",
		"/clanker-host/test-env/connect-vm/inputs/"} {
		if err := hosts.Put(context.Background(), name, "x"); err == nil {
			t.Errorf("Put(%s): no error", name)
		}
		if err := hosts.Delete(context.Background(), name); err == nil {
			t.Errorf("Delete(%s): no error", name)
		}
	}
	if len(writer.puts)+len(writer.deletes) != 0 {
		t.Errorf("calls: %d puts, %d deletes", len(writer.puts), len(writer.deletes))
	}
}

func TestADeleteOfAParameterThatIsNotThereIsNoError(t *testing.T) {
	writer := &fakeWriter{err: &types.ParameterNotFound{}}
	if err := (HostInputs{API: writer}).Delete(context.Background(),
		licenceParameter); err != nil {
		t.Errorf("Delete() = %v", err)
	}
}

// A refused write names the rights and the installer, never the value.
func TestARefusedWriteSaysWhichRightIsMissing(t *testing.T) {
	writer := &fakeWriter{err: &smithy.GenericAPIError{Code: "AccessDeniedException",
		Message: "not authorized to perform: ssm:PutParameter"}}
	err := (HostInputs{API: writer}).Put(context.Background(), licenceParameter,
		"secret-licence-text")
	var answer smithy.APIError
	if !errors.As(err, &answer) || !strings.Contains(err.Error(), "installer of this release") ||
		strings.Contains(err.Error(), "secret-licence-text") {
		t.Errorf("Put() = %v", err)
	}
}
