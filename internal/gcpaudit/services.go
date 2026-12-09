// Package gcpaudit checks the Google Cloud permission table against a live project with APIs
// that work without billing: IAM, Policy Troubleshooter and Cloud Resource Manager. It checks
// the names of the permissions, refreshes the permissions of the predefined roles, asks
// Policy Troubleshooter whether a principal has the permissions of its layer, and makes or
// removes the service accounts and bindings of the agent identities for that check. Only the
// setup and the teardown change anything, and only when asked to.
package gcpaudit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"golang.org/x/oauth2"
	crmv1 "google.golang.org/api/cloudresourcemanager/v1"
	crm "google.golang.org/api/cloudresourcemanager/v3"
	"google.golang.org/api/googleapi"
	iam "google.golang.org/api/iam/v1"
	"google.golang.org/api/option"
	troubleshooter "google.golang.org/api/policytroubleshooter/v3"
)

// userAgent names the program in each request. It carries nothing about the person.
const userAgent = "clanker"

// Services are the clients of the audit.
type Services struct {
	IAM             *iam.Service
	Troubleshooter  *troubleshooter.Service
	ResourceManager *crm.Service
	Ancestry        *crmv1.Service
	// Pause waits between the attempts of a call that Google throttled. Nil is Sleep.
	Pause Pause
}

// The path of each API below the address of a stand-in, as internal/gcptest serves them.
const (
	iamPath             = "/iam/"
	troubleshooterPath  = "/policytroubleshooter/"
	resourceManagerPath = "/cloudresourcemanager/"
)

// NewServices makes the clients of the audit with the sign-in of source. Each call names the
// project as its quota project, so the APIs of the project answer it. standIn is the address
// of a stand-in for the Google APIs, or "" for Google.
func NewServices(ctx context.Context, source oauth2.TokenSource, project,
	standIn string) (Services, error) {
	at := func(path string) []option.ClientOption {
		options := []option.ClientOption{option.WithTokenSource(source),
			option.WithQuotaProject(project), option.WithUserAgent(userAgent)}
		if standIn != "" {
			options = append(options, option.WithEndpoint(standIn+path))
		}
		return options
	}
	var s Services
	var err error
	if s.IAM, err = iam.NewService(ctx, at(iamPath)...); err != nil {
		return Services{}, fmt.Errorf("make the client of IAM: %w", err)
	}
	if s.Troubleshooter, err = troubleshooter.NewService(ctx,
		at(troubleshooterPath)...); err != nil {
		return Services{}, fmt.Errorf("make the client of Policy Troubleshooter: %w", err)
	}
	if s.ResourceManager, err = crm.NewService(ctx, at(resourceManagerPath)...); err != nil {
		return Services{}, fmt.Errorf("make the client of Cloud Resource Manager: %w", err)
	}
	if s.Ancestry, err = crmv1.NewService(ctx, at(resourceManagerPath)...); err != nil {
		return Services{}, fmt.Errorf("make the client of Cloud Resource Manager: %w", err)
	}
	return s, nil
}

// ProjectName is the full resource name of a project.
func ProjectName(project string) string {
	return "//cloudresourcemanager.googleapis.com/projects/" + project
}

// Pause waits for a time, or until ctx ends: then it returns the error of ctx.
type Pause func(ctx context.Context, wait time.Duration) error

// Sleep is the Pause of a real run: it waits on a timer.
func Sleep(ctx context.Context, wait time.Duration) error {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// A call that Google throttles (HTTP 429) waits firstWait, twice as long after each further
// throttling, and gives up after attempts calls.
const (
	attempts  = 6
	firstWait = time.Second
)

// retry makes a call and makes it again while Google throttles it.
func retry[T any](ctx context.Context, pause Pause, call func() (T, error)) (T, error) {
	if pause == nil {
		pause = Sleep
	}
	wait := firstWait
	for attempt := 1; ; attempt++ {
		result, err := call()
		if err == nil || statusOf(err) != http.StatusTooManyRequests || attempt == attempts {
			return result, err
		}
		if err := pause(ctx, wait); err != nil {
			var none T
			return none, err
		}
		wait *= 2
	}
}

// statusOf returns the HTTP status of an error of a Google API, or 0.
func statusOf(err error) int {
	var answer *googleapi.Error
	if errors.As(err, &answer) {
		return answer.Code
	}
	return 0
}

// apiDisabled tells whether Google refused a call because its API is not enabled in the
// quota project.
func apiDisabled(err error) bool {
	var answer *googleapi.Error
	if !errors.As(err, &answer) || answer.Code != http.StatusForbidden {
		return false
	}
	for _, item := range answer.Errors {
		if item.Reason == "accessNotConfigured" || item.Reason == "SERVICE_DISABLED" {
			return true
		}
	}
	return strings.Contains(answer.Message, "has not been used in project") ||
		strings.Contains(answer.Message, "SERVICE_DISABLED")
}

// explainAPI wraps an error of a call to an API with what to do when the API is disabled.
// The audit never enables an API itself.
func explainAPI(err error, api, project string) error {
	if apiDisabled(err) {
		return fmt.Errorf("%s is not enabled in the project %s, which is the quota project "+
			"of the audit. It costs nothing and needs no billing; enable it in the console, "+
			"or ask the owner of the project: %w", api, project, err)
	}
	return err
}
