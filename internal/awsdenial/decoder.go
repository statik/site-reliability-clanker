package awsdenial

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iamtoolbox"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
)

// ToolboxAPI is the call of the IAM toolbox that a Decoder makes.
type ToolboxAPI interface {
	GetRequestAuthorizationDetails(ctx context.Context,
		params *iamtoolbox.GetRequestAuthorizationDetailsInput,
		optFns ...func(*iamtoolbox.Options)) (*detailsOutput, error)
}

// STSAPI is the call of STS that a Decoder makes.
type STSAPI interface {
	DecodeAuthorizationMessage(ctx context.Context, params *sts.DecodeAuthorizationMessageInput,
		optFns ...func(*sts.Options)) (*sts.DecodeAuthorizationMessageOutput, error)
}

// detailsOutput is a response of GetRequestAuthorizationDetails.
type detailsOutput = iamtoolbox.GetRequestAuthorizationDetailsOutput

// Defaults of a Decoder.
const (
	// defaultRegion is the region of a reference when neither the text nor the Decoder
	// names one: the region where IAM, a global service, answers.
	defaultRegion = "us-east-1"
	// defaultPause is the wait before another try when AWS has no details yet. AWS records
	// them a few seconds after the refusal.
	defaultPause = 3 * time.Second
	// tries is the number of tries for details that AWS has not recorded yet.
	tries = 3
	// maxPages is the largest number of pages of evaluations that a Decoder reads.
	maxPages = 5
	// timeout bounds all the calls of one Explain.
	timeout = time.Minute
)

// Decoder reads the reasons of refusals with the credentials of its clients. The caller
// needs iam:GetRequestAuthorizationDetails and sts:DecodeAuthorizationMessage, and must be
// in the account or the organization of the refusal.
type Decoder struct {
	// Toolbox returns a client of the IAM toolbox in a region.
	Toolbox func(region string) ToolboxAPI
	// STS returns a client of STS in a region.
	STS func(region string) STSAPI
	// Region is the region of a reference that names none. Empty means us-east-1.
	Region string
	// Caller names the identity of the clients in the line that says why it could not
	// read a reason, such as "the role of the core".
	Caller string
	// Pause is the wait before another try when AWS has no details yet. Zero means 3
	// seconds.
	Pause time.Duration
}

// Explain returns the reason of each refusal that text points at, one block of lines for
// each reference. A reason that cannot be read is one line that says why. A refusal without
// a reference is one line that says so. Text without a refusal gives nothing.
func (d Decoder) Explain(ctx context.Context, text string) []string {
	refs := Find(text)
	if len(refs) == 0 {
		if Refused(text) {
			return []string{"AWS gave no authorization ID and no encoded message with this " +
				"refusal, so its reason cannot be read."}
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	blocks := []string{}
	for _, ref := range refs {
		blocks = append(blocks, d.explain(ctx, ref))
	}
	return blocks
}

func (d Decoder) explain(ctx context.Context, ref Ref) string {
	region := d.regionOf(ref)
	if ref.Encoded != "" {
		decoded, err := d.Decode(ctx, region, ref.Encoded)
		if err != nil {
			return d.failure("decode the encoded authorization failure message", region,
				"sts:DecodeAuthorizationMessage", err)
		}
		return renderDecoded(decoded)
	}
	details, err := d.Details(ctx, region, ref.ID)
	if err != nil {
		return d.failure("read the details of authorization "+ref.ID, region,
			"iam:GetRequestAuthorizationDetails", err)
	}
	return renderDetails(ref.ID, region, details)
}

func (d Decoder) regionOf(ref Ref) string {
	switch {
	case ref.Region != "":
		return ref.Region
	case d.Region != "":
		return d.Region
	default:
		return defaultRegion
	}
}

// Details returns the authorization details of an ID in a region, with every page of its
// evaluations up to maxPages. It tries again when AWS has not recorded them yet.
func (d Decoder) Details(ctx context.Context, region, id string) (*detailsOutput, error) {
	if d.Toolbox == nil {
		return nil, errors.New("no client of the IAM toolbox")
	}
	client := d.Toolbox(region)
	var all *detailsOutput
	var next *string
	for page := 0; page < maxPages; page++ {
		out, err := d.page(ctx, client, id, next)
		if err != nil {
			return nil, err
		}
		all = merge(all, out)
		if next = out.NextToken; next == nil {
			break
		}
	}
	return all, nil
}

// page reads one page of details, and tries again while AWS has not recorded them.
func (d Decoder) page(ctx context.Context, client ToolboxAPI, id string, next *string) (
	*detailsOutput, error) {
	input := &iamtoolbox.GetRequestAuthorizationDetailsInput{AuthorizationId: aws.String(id),
		NextToken: next}
	for try := 1; ; try++ {
		out, err := client.GetRequestAuthorizationDetails(ctx, input)
		if err == nil || try == tries || errorCode(err) != "ResourceNotFoundException" {
			return out, err
		}
		if err := d.wait(ctx); err != nil {
			return nil, err
		}
	}
}

func (d Decoder) wait(ctx context.Context) error {
	pause := d.Pause
	if pause == 0 {
		pause = defaultPause
	}
	timer := time.NewTimer(pause)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// merge adds a page of details to the pages before it. The policies and the request context
// of a page add to those of the pages before.
func merge(all, page *detailsOutput) *detailsOutput {
	if all == nil {
		return page
	}
	all.Evaluations = append(all.Evaluations, page.Evaluations...)
	known := map[string]bool{}
	for _, policy := range all.Policies {
		known[aws.ToString(policy.Uri)] = true
	}
	for _, policy := range page.Policies {
		if !known[aws.ToString(policy.Uri)] {
			all.Policies = append(all.Policies, policy)
		}
	}
	if all.RequestContext == nil {
		all.RequestContext = page.RequestContext
	} else {
		maps.Copy(all.RequestContext, page.RequestContext)
	}
	return all
}

// Decode returns the decoded text of an encoded authorization failure message.
func (d Decoder) Decode(ctx context.Context, region, message string) (string, error) {
	if d.STS == nil {
		return "", errors.New("no client of STS")
	}
	out, err := d.STS(region).DecodeAuthorizationMessage(ctx,
		&sts.DecodeAuthorizationMessageInput{EncodedMessage: aws.String(message)})
	if err != nil {
		return "", err
	}
	return aws.ToString(out.DecodedMessage), nil
}

// failure is the line that says why a reason could not be read.
func (d Decoder) failure(what, region, action string, err error) string {
	caller := d.Caller
	if caller == "" {
		caller = "this identity"
	}
	switch errorCode(err) {
	case "AccessDeniedException", "AccessDenied":
		return fmt.Sprintf("Could not %s in %s: %s lacks the permission %s.", what, region,
			caller, action)
	case "ResourceNotFoundException":
		return fmt.Sprintf("Could not %s in %s: AWS has no such details. AWS keeps them for "+
			"24 hours in the region of the refusal, and only the account or the "+
			"organization of the refusal can read them.", what, region)
	case "InvalidAuthorizationMessageException":
		return fmt.Sprintf("Could not %s in %s: STS says that the message is not valid.",
			what, region)
	}
	return fmt.Sprintf("Could not %s in %s: %v", what, region, err)
}

func errorCode(err error) string {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		return apiErr.ErrorCode()
	}
	return ""
}
