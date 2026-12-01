package setup

import (
	"context"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/service/iamtoolbox"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/statik/site-reliability-clanker/internal/awsdenial"
)

// decoder returns the decoder of the access denials of AWS with the sign-in of the session.
// A reference that names no region is read in the region of the session.
func (a AWS) decoder(ctx context.Context) awsdenial.Decoder {
	return awsdenial.Decoder{Region: a.Region, Caller: "your sign-in",
		Toolbox: func(region string) awsdenial.ToolboxAPI {
			cfg, err := a.config(ctx, region)
			if err != nil {
				return unavailable{err}
			}
			return a.SDK.clients.Toolbox(cfg)
		},
		STS: func(region string) awsdenial.STSAPI {
			cfg, err := a.config(ctx, region)
			if err != nil {
				return unavailable{err}
			}
			return a.SDK.clients.STS(cfg)
		}}
}

// unavailable is a client of a session whose configuration could not be made. Each call
// gives the error of the configuration.
type unavailable struct{ err error }

func (u unavailable) GetRequestAuthorizationDetails(context.Context,
	*iamtoolbox.GetRequestAuthorizationDetailsInput, ...func(*iamtoolbox.Options)) (
	*iamtoolbox.GetRequestAuthorizationDetailsOutput, error) {
	return nil, u.err
}

func (u unavailable) DecodeAuthorizationMessage(context.Context,
	*sts.DecodeAuthorizationMessageInput, ...func(*sts.Options)) (
	*sts.DecodeAuthorizationMessageOutput, error) {
	return nil, u.err
}

// maxStepOutput is how much of the end of the output of a step the installer keeps.
const maxStepOutput = 1 << 20

// stepOutput keeps the end of what a step printed, redacted, so that a failed step can
// explain the access denials in all of it, not only in the end that its error quotes.
type stepOutput struct {
	mu   sync.Mutex
	text []byte
}

func (s *stepOutput) add(line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.text = append(append(s.text, line...), '\n')
	if len(s.text) > maxStepOutput {
		s.text = s.text[len(s.text)-maxStepOutput:]
	}
}

func (s *stepOutput) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.text = nil
}

func (s *stepOutput) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.text)
}

// explainDenials writes why AWS denied access in a failed step: from all that the step
// printed and its error, with the sign-in of the session. The log redacts the reasons. A
// step that was stopped explains nothing.
func (r *installRun) explainDenials(ctx context.Context, stepErr error) {
	if ctx.Err() != nil {
		return
	}
	r.out.Flush()
	reasons := r.aws.decoder(ctx).Explain(ctx, r.output.String()+"\n"+stepErr.Error())
	r.logReasons(reasons)
}

// logReasons writes the reasons of access denials into the log, line by line.
func (r *installRun) logReasons(reasons []string) {
	if len(reasons) == 0 {
		return
	}
	r.log("Why AWS denied access:")
	for _, reason := range reasons {
		for _, line := range strings.Split(reason, "\n") {
			r.log("%s", line)
		}
	}
}
