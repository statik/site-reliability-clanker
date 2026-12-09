package ownsettings

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/aws/smithy-go"
)

// ParameterAPI is the call of Systems Manager that Parameters uses. The client of
// awsparams.NewWriter has it.
type ParameterAPI interface {
	PutParameter(ctx context.Context, in *ssm.PutParameterInput,
		options ...func(*ssm.Options)) (*ssm.PutParameterOutput, error)
}

// Parameters keeps the settings on AWS, as SecureString parameters below the path of the
// settings of the core, such as /src/prod/CLANKER_SLACK_BOT_TOKEN. The home stack makes
// each of them with the placeholder, and the role of the core may write only these three,
// with the key of the settings.
//
// Clear writes the placeholder back, and does not delete the parameter. The parameter then
// stays as the home stack made it, so the next apply of the stack changes nothing, and the
// role needs no right to delete. Parameter Store keeps the values before in the history of
// the parameter. A principal reads them only with ssm:GetParameterHistory and the right to
// decrypt with the key, such as the person who applies the home stack. The role of the core
// has no ssm:GetParameterHistory.
type Parameters struct {
	API ParameterAPI
	// Path is the path of the settings, CLANKER_PARAMETER_PATH, such as /src/prod.
	Path string
	// KeyID is the key of the settings, such as awsparams.SettingsKey of the environment.
	// Without it Parameter Store would use the key of the account that AWS manages.
	KeyID string
}

// Put writes value as the setting name, and replaces the value before.
func (p Parameters) Put(ctx context.Context, name, value string) error {
	if err := checkValue(name, value); err != nil {
		return err
	}
	return hide(p.put(ctx, name, value), value)
}

// Clear writes the placeholder as the setting name.
func (p Parameters) Clear(ctx context.Context, name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	return p.put(ctx, name, Placeholder)
}

func (p Parameters) put(ctx context.Context, name, value string) error {
	if !strings.HasPrefix(p.Path, "/") || strings.Trim(p.Path, "/") == "" {
		return fmt.Errorf("the parameter path %q is not valid: use a path such as /src/prod",
			p.Path)
	}
	if p.KeyID == "" {
		return fmt.Errorf("the write of %s names no key: give the key of the settings", name)
	}
	parameter := strings.TrimRight(p.Path, "/") + "/" + name
	_, err := p.API.PutParameter(ctx, &ssm.PutParameterInput{Name: aws.String(parameter),
		Value: aws.String(value), Type: types.ParameterTypeSecureString,
		KeyId: aws.String(p.KeyID), Overwrite: aws.Bool(true),
		Tier: types.ParameterTierStandard})
	if err != nil {
		return fmt.Errorf("write the parameter %s: %w%s", parameter, err, parameterAdvice(err))
	}
	return nil
}

// parameterAdvice says what to check after a failed write: the rights of the role of the
// core when Systems Manager answered with an error, and the network when no answer came.
func parameterAdvice(err error) string {
	var answer smithy.APIError
	if errors.As(err, &answer) {
		return ". The role of the core needs ssm:PutParameter on the parameter and " +
			"kms:Encrypt with the key of its settings: the home stack of this release gives " +
			"them, so run the installer of this release"
	}
	return ". No answer came from Systems Manager: check that the core reaches its HTTPS " +
		"endpoint in its region"
}
