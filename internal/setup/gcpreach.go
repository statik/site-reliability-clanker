package setup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"google.golang.org/api/certificatemanager/v1"
)

// phaseOne applies the home stack on Google Cloud through a guarded plan and records its
// outputs.
func (r *gcpRun) phaseOne(ctx context.Context) error {
	if err := r.stack.prepare(ctx); err != nil {
		return err
	}
	if err := r.stack.apply(ctx, "phase 1", phaseVars{}); err != nil {
		return err
	}
	var outputs GCPHomeOutputs
	if err := r.stack.publicOutputs(ctx, &outputs); err != nil {
		return err
	}
	if outputs.OIDCIssuer == "" || outputs.Certificate == "" || len(outputs.NameServers) == 0 {
		return errors.New("the home stack has no oidc_issuer, certificate or name_servers in " +
			"its outputs")
	}
	r.record.Outputs = outputs
	return r.save()
}

// delegationTime is how long the step of the delegation waits for public DNS: the person
// adds the records in the parent zone meanwhile.
const delegationTime = 15 * time.Minute

// delegate prints the NS records that the parent zone of the domain needs, and waits until
// public DNS names the name servers of the zone. Google issues the certificate only then.
func (r *gcpRun) delegate(ctx context.Context) error {
	outputs := r.record.Outputs
	if outputs.Domain == "" || len(outputs.NameServers) == 0 {
		return errors.New("the record has no zone of the names: run the installation from " +
			"its first step")
	}
	r.log("Add these %d NS records for %s in its parent zone, for example as one record set "+
		"of the type NS in Route 53, with a TTL of 300 seconds:", len(outputs.NameServers),
		outputs.Domain)
	for _, server := range outputs.NameServers {
		r.log("  %s. NS %s", outputs.Domain, server)
	}
	answer, delegated, err := r.awaitDelegation(ctx, outputs)
	if err != nil {
		return err
	}
	if !delegated {
		return fmt.Errorf("public DNS does not delegate %s to the zone of the names: it "+
			"answers %s. Add the NS records above in the parent zone, then run the "+
			"installation again: it goes on from this step", outputs.Domain, answer)
	}
	r.log("Public DNS delegates %s to the zone of the names.", outputs.Domain)
	return nil
}

// awaitDelegation asks public DNS for the name servers of the domain until they are those
// of the zone, up to delegationTime. It returns the last answer in words.
func (r *gcpRun) awaitDelegation(ctx context.Context, outputs GCPHomeOutputs) (string, bool,
	error) {
	answer := ""
	limit := cmp.Or(r.GCPInstaller.delegationTime, delegationTime)
	delegated, err := r.poll(ctx, int(limit/r.wait())+1, func(try int) bool {
		servers, err := r.lookupNS(ctx, outputs.Domain)
		if err == nil && sameServers(servers, outputs.NameServers) {
			return true
		}
		answer = nsAnswer(servers, err)
		if try == 1 {
			r.log("Public DNS does not show the delegation yet (%s). The step waits up to "+
				"%s.", answer, limit)
		}
		return false
	})
	return answer, delegated, err
}

// poll calls check until it reports done, at most tries times, with a pause between. It
// gives check the number of the try, from 1.
func (r *gcpRun) poll(ctx context.Context, tries int, check func(try int) bool) (bool, error) {
	for try := 1; try <= tries; try++ {
		if check(try) {
			return true, nil
		}
		if try == tries {
			break
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(r.wait()):
		}
	}
	return false, nil
}

func nsAnswer(answer []string, err error) string {
	if err != nil {
		return err.Error()
	}
	if len(answer) == 0 {
		return "no name servers"
	}
	return strings.Join(answer, ", ")
}

// certificateTime is how long the step waits for Google to issue the certificate. Google
// documents that it can take up to an hour; often it takes minutes.
const certificateTime = 60 * time.Minute

// waitCertificate waits until the managed certificate of the names is ACTIVE, and reports
// each new state and each failed attempt of the authorization of a name.
func (r *gcpRun) waitCertificate(ctx context.Context) error {
	service, err := certificatemanager.NewService(ctx, r.options("/certificatemanager/")...)
	if err != nil {
		return fmt.Errorf("make the client of Certificate Manager: %w", err)
	}
	watch := &certificateWatch{run: r, service: service, name: r.record.Outputs.Certificate}
	limit := cmp.Or(r.GCPInstaller.certificateTime, certificateTime)
	ended, err := r.poll(ctx, int(limit/r.wait())+1, func(int) bool {
		return watch.look(ctx)
	})
	switch {
	case err != nil:
		return err
	case watch.err != nil:
		return fmt.Errorf("read the certificate %s: %w", watch.name, watch.err)
	case watch.state == "ACTIVE":
		return nil
	case ended:
		return fmt.Errorf("Google did not issue the certificate %s: %s", watch.name, watch.seen)
	}
	return fmt.Errorf("the certificate %s is not active after %s: %s. Run the installation "+
		"again: it goes on from this step", watch.name, limit, watch.seen)
}

// certificateWatch reads a certificate until it is active or failed, and logs each new
// report of it.
type certificateWatch struct {
	run     *gcpRun
	service *certificatemanager.Service
	name    string
	// seen is the last report, state the last state, and err the error of the last read.
	seen, state string
	err         error
}

// look reads the certificate once and says whether the wait ends.
func (w *certificateWatch) look(ctx context.Context) bool {
	certificate, err := w.service.Projects.Locations.Certificates.Get(w.name).Context(ctx).Do()
	if err != nil || certificate.Managed == nil {
		w.err = cmpError(err, fmt.Errorf("it is not a Google-managed certificate"))
		return true
	}
	w.state = certificate.Managed.State
	if report := certificateReport(certificate.Managed); report != w.seen {
		w.seen = report
		w.run.log("The certificate is %s.", report)
	}
	return w.state == "ACTIVE" || w.state == "FAILED"
}

// cmpError returns err, or fallback when err is nil.
func cmpError(err, fallback error) error {
	if err != nil {
		return err
	}
	return fallback
}

// certificateReport says the state of a managed certificate, its issue and the failed
// attempts of the authorization of its names.
func certificateReport(managed *certificatemanager.ManagedCertificate) string {
	parts := []string{strings.ToLower(managed.State)}
	if issue := managed.ProvisioningIssue; issue != nil && issue.Reason != "" {
		parts = append(parts, fmt.Sprintf("issue %s: %s", issue.Reason, issue.Details))
	}
	for _, attempt := range managed.AuthorizationAttemptInfo {
		if attempt.FailureReason != "" {
			parts = append(parts, fmt.Sprintf("the authorization of %s failed (%s): %s",
				attempt.Domain, attempt.FailureReason, attempt.Details))
		}
	}
	return strings.Join(parts, "; ")
}

// gcpIdentityAdvice says what a person checks on Google Cloud when this machine does not
// reach Keycloak through the load balancer.
var gcpIdentityAdvice = identityAdvice{logs: "The log of Keycloak is in Cloud Logging, as " +
	"the logs of its Cloud Run service",
	path: "The load balancer is internal: it has an address of the subnet. Check the path from " +
		"this machine into the network (a VPN, an interconnect or a peering), or choose the " +
		"tunnel of the desktop app with --access tunnel"}

// reachKeycloak asks Keycloak for its discovery document through the load balancer, from
// this machine. With the access through the network, it must answer, as on AWS. With the
// tunnel, this machine often has no path into the network, and the tunnel goes through the
// relay of the core, which phase 1 does not start: then the step checks what it can see
// from outside, and the request through the tunnel comes with the core.
func (r *gcpRun) reachKeycloak(ctx context.Context) error {
	outputs := r.record.Outputs
	discovery := outputs.OIDCIssuer + "/.well-known/openid-configuration"
	path := identityPath{client: r.HTTP, resolve: r.resolve, wait: r.wait(),
		advice: gcpIdentityAdvice}
	if r.record.Access == AccessTunnel {
		return r.reachWithoutPath(ctx, path, discovery)
	}
	attempt, err := path.poll(ctx, discovery)
	if err != nil {
		return err
	}
	return r.reached(attempt, discovery)
}

// reached checks the issuer of the answer of Keycloak.
func (r *gcpRun) reached(attempt identityAttempt, discovery string) error {
	issuer := r.record.Outputs.OIDCIssuer
	if attempt.issuer != issuer {
		return fmt.Errorf("Keycloak answers at %s with the issuer %q, and the core expects %q: "+
			"the core could not sign anyone in", discovery, attempt.issuer, issuer)
	}
	r.log("This machine reached Keycloak through the load balancer: %s (%s) answers.",
		discovery, strings.Join(attempt.addresses, ", "))
	return nil
}

// reachWithoutPath is the check of the access through the tunnel. A machine that has a path
// into the network all the same asks Keycloak. A machine without one checks that both names
// resolve to the address of the load balancer.
func (r *gcpRun) reachWithoutPath(ctx context.Context, path identityPath,
	discovery string) error {
	attempt := path.try(ctx, discovery)
	if attempt.err == nil {
		return r.reached(attempt, discovery)
	}
	if attempt.status != 0 {
		return identityFailure(discovery, attempt, path.advice)
	}
	outputs := r.record.Outputs
	for _, address := range []string{outputs.CoreURL, outputs.IDPURL} {
		host := hostOf(address)
		addresses, err := r.resolve(ctx, host)
		if err != nil {
			return fmt.Errorf("the name %s does not resolve from this machine: %w. Check the "+
				"delegation of %s, then run the installation again", host, err, outputs.Domain)
		}
		if !slices.Contains(addresses, outputs.LoadBalancer) {
			return fmt.Errorf("the name %s resolves to %s, not to the load balancer at %s",
				host, strings.Join(addresses, ", "), outputs.LoadBalancer)
		}
	}
	r.log("This machine has no path into the network (%v), as the tunnel expects. Both names "+
		"resolve to the load balancer at %s, its certificate is active, and Keycloak answered "+
		"its startup probe during the apply. The request through the tunnel needs the relay "+
		"of the core, which phase 2 starts.", attempt.err, outputs.LoadBalancer)
	return nil
}
