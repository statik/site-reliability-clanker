package setup

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// awsIdentityAdvice says what a person checks on AWS when this machine does not reach
// Keycloak through the load balancer.
var awsIdentityAdvice = identityAdvice{logs: "The log of Keycloak is in CloudWatch Logs",
	path: "The load balancer is internal: it admits the address ranges of the " +
		"network, the ranges of access_cidrs and the security group of a router. Check the " +
		"path from this machine into the network (a router, a VPN, a peering or a transit " +
		"gateway), or add the address range that this machine comes from with --access-cidr " +
		"or in the step Network of the wizard"}

// identityAdvice says where the log of Keycloak is and how a person checks the path into
// the network of a cloud.
type identityAdvice struct {
	logs, path string
}

// identityPath is how this machine asks Keycloak for its discovery document through the
// load balancer.
type identityPath struct {
	client  *http.Client
	resolve func(ctx context.Context, host string) ([]string, error)
	wait    time.Duration
	advice  identityAdvice
}

// identityTries is the number of requests for the discovery document of Keycloak, and
// pathTries the number in a row that may fail before an answer of the load balancer.
// Names and the health of the target take a moment after the apply; a path that does not
// exist does not appear by waiting.
const (
	identityTries = 30
	pathTries     = 6
)

// identityAttempt is one request for the discovery document through the load balancer.
type identityAttempt struct {
	addresses []string
	// status is the HTTP status of the answer, or 0 without an answer.
	status int
	issuer string
	err    error
}

// checkIdentity resolves the two names of the load balancer and asks Keycloak for its
// discovery document through it, from this machine, before anything is built. The browser
// of the person and the health check of the installer need the same path. When it fails,
// the run stops and keeps all that phase 1 made, so the next run goes on from here.
func (r *installRun) checkIdentity(ctx context.Context) error {
	outputs := r.record.Outputs
	if outputs.OIDCIssuer == "" || outputs.CoreURL == "" {
		return errors.New("the home stack has no core_url or oidc_issuer in its outputs: run " +
			"the installation from its first step")
	}
	core := hostOf(outputs.CoreURL)
	if addresses, err := r.resolve(ctx, core); err == nil {
		r.log("%s is %s.", core, strings.Join(addresses, ", "))
	} else {
		r.log("%s does not resolve yet: %v.", core, err)
	}
	discovery := outputs.OIDCIssuer + "/.well-known/openid-configuration"
	attempt, err := r.identityPath().poll(ctx, discovery)
	if err != nil {
		return err
	}
	if attempt.issuer != outputs.OIDCIssuer {
		return fmt.Errorf("Keycloak answers at %s with the issuer %q, and the core expects %q: "+
			"the core could not sign anyone in", discovery, attempt.issuer, outputs.OIDCIssuer)
	}
	r.log("This machine reached Keycloak through the load balancer: %s (%s) answers.",
		discovery, strings.Join(attempt.addresses, ", "))
	return nil
}

// identityPath is the path of this run from this machine to Keycloak.
func (r *installRun) identityPath() identityPath {
	return identityPath{client: r.HTTP, resolve: r.resolve, wait: r.wait(),
		advice: awsIdentityAdvice}
}

// poll requests the discovery document until Keycloak answers it, while the load balancer
// answers at most identityTries times, and without an answer pathTries times.
func (p identityPath) poll(ctx context.Context, discovery string) (identityAttempt, error) {
	for try := 1; ; try++ {
		attempt := p.try(ctx, discovery)
		if attempt.err == nil {
			return attempt, nil
		}
		limit := identityTries
		if attempt.status == 0 {
			limit = pathTries
		}
		if try >= limit {
			return attempt, identityFailure(discovery, attempt, p.advice)
		}
		select {
		case <-ctx.Done():
			return attempt, ctx.Err()
		case <-time.After(p.wait):
		}
	}
}

// try resolves the name of Keycloak and requests the discovery document.
func (p identityPath) try(ctx context.Context, discovery string) identityAttempt {
	host := hostOf(discovery)
	addresses, err := p.resolve(ctx, host)
	if err != nil {
		return identityAttempt{err: fmt.Errorf("the name %s does not resolve from this "+
			"machine: %w", host, err)}
	}
	attempt := identityAttempt{addresses: addresses}
	client := p.client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, discovery, nil)
	if err != nil {
		attempt.err = err
		return attempt
	}
	response, err := client.Do(request)
	if err != nil {
		attempt.err = err
		return attempt
	}
	defer response.Body.Close()
	attempt.status = response.StatusCode
	if response.StatusCode != http.StatusOK {
		attempt.err = fmt.Errorf("HTTP %d", response.StatusCode)
		return attempt
	}
	var document struct {
		Issuer string `json:"issuer"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&document); err != nil {
		attempt.err = fmt.Errorf("the answer is not a discovery document: %w", err)
		return attempt
	}
	attempt.issuer = document.Issuer
	return attempt
}

// identityFailure says what was tried, what answered and what the person can check.
func identityFailure(discovery string, attempt identityAttempt, advice identityAdvice) error {
	host := hostOf(discovery)
	where := fmt.Sprintf("%s (%s)", host, strings.Join(attempt.addresses, ", "))
	var certificate *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	switch {
	case len(attempt.addresses) == 0:
		return fmt.Errorf("this machine requested %s: %w. The installer created the name in "+
			"the public zone; check the DNS resolver of this machine, then run the "+
			"installation again: it goes on from this check", discovery, attempt.err)
	case attempt.status != 0:
		return fmt.Errorf("this machine reached the load balancer at %s, so the path works, "+
			"but Keycloak did not serve %s: %w. %s; run the installation again to go on from "+
			"this check", where, discovery, attempt.err, advice.logs)
	case errors.As(attempt.err, &certificate) || errors.As(attempt.err, &record):
		return fmt.Errorf("the TLS handshake with %s failed: %w. Something between this "+
			"machine and the load balancer answers for the name, such as a proxy", where,
			attempt.err)
	default:
		return fmt.Errorf("this machine cannot reach the load balancer at %s for %s: %w. %s, "+
			"then run the installation again: it goes on from this check", where, discovery,
			attempt.err, advice.path)
	}
}

func (r *installRun) resolve(ctx context.Context, host string) ([]string, error) {
	if r.Resolve != nil {
		return r.Resolve(ctx, host)
	}
	return net.DefaultResolver.LookupHost(ctx, host)
}

// hostOf returns the host name of a URL, or the text itself.
func hostOf(address string) string {
	parsed, err := url.Parse(address)
	if err != nil || parsed.Hostname() == "" {
		return address
	}
	return parsed.Hostname()
}
