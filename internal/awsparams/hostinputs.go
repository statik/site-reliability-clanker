package awsparams

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials/ec2rolecreds"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/aws/smithy-go"
)

// hostInputName is the name of a parameter of an input of a host pack (docs/PACKS.md E.6):
// /clanker-host/<env>/<pack>/inputs/<key>. The role of the core may write only these.
var hostInputName = regexp.MustCompile(
	`^/clanker-host/[a-z][a-z0-9-]{1,23}/[a-z][a-z0-9-]{0,30}/inputs/[a-z][a-z0-9-]{0,62}$`)

// Writer is the part of the client of Systems Manager that HostInputs uses.
type Writer interface {
	PutParameter(ctx context.Context, in *ssm.PutParameterInput,
		options ...func(*ssm.Options)) (*ssm.PutParameterOutput, error)
	DeleteParameter(ctx context.Context, in *ssm.DeleteParameterInput,
		options ...func(*ssm.Options)) (*ssm.DeleteParameterOutput, error)
}

// NewWriter returns Systems Manager in the region, with the credentials of the role of the
// instance.
func NewWriter(region string) Writer {
	return ssm.New(ssm.Options{Region: region,
		Credentials: aws.NewCredentialsCache(ec2rolecreds.New())})
}

// HostInputs writes the inputs of host packs, such as a licence, as SecureString parameters
// that the instance role of the host decrypts through Systems Manager. KeyID is the key of
// the settings of the core, whose policy lets the instance roles of the environment decrypt
// these parameters and nothing else of it.
type HostInputs struct {
	API   Writer
	KeyID string
}

// SettingsKey returns the alias of the key of the settings of the core of an environment,
// as the home stack names it.
func SettingsKey(env string) string { return "alias/clanker-" + env + "-settings" }

// Put writes the value of a parameter, a standard SecureString, and replaces the value
// before. No error holds the value.
func (h HostInputs) Put(ctx context.Context, name, value string) error {
	if !hostInputName.MatchString(name) {
		return fmt.Errorf("the parameter %s is not an input of a host pack", name)
	}
	_, err := h.API.PutParameter(ctx, &ssm.PutParameterInput{Name: aws.String(name),
		Value: aws.String(value), Type: types.ParameterTypeSecureString,
		KeyId: aws.String(h.KeyID), Overwrite: aws.Bool(true),
		Tier: types.ParameterTierStandard})
	if err != nil {
		return fmt.Errorf("write the parameter %s: %w%s", name, err, writeAdvice(err))
	}
	return nil
}

// Delete removes a parameter. A parameter that is not there is no error.
func (h HostInputs) Delete(ctx context.Context, name string) error {
	if !hostInputName.MatchString(name) {
		return fmt.Errorf("the parameter %s is not an input of a host pack", name)
	}
	_, err := h.API.DeleteParameter(ctx, &ssm.DeleteParameterInput{Name: aws.String(name)})
	var missing *types.ParameterNotFound
	if err != nil && !errors.As(err, &missing) {
		return fmt.Errorf("remove the parameter %s: %w%s", name, err, writeAdvice(err))
	}
	return nil
}

// writeAdvice says what to check after a failed write: the rights of the role of the core
// when Systems Manager answered with an error, and the network when no answer came.
func writeAdvice(err error) string {
	var answer smithy.APIError
	if errors.As(err, &answer) {
		return ". The role of the core needs ssm:PutParameter and ssm:DeleteParameter below " +
			"/clanker-host/<env>/, and kms:Encrypt with the key of its settings: the " +
			"installer of this release gives them (docs/PACKS.md E.11)"
	}
	return ". No answer came from Systems Manager: check that the core reaches its HTTPS " +
		"endpoint in its region"
}
