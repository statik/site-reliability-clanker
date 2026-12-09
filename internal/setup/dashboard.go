package setup

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/statik/site-reliability-clanker/internal/release"
)

// awsDashboardTimeout is how long the wizard waits for /healthz of the control plane on
// AWS. awsDashboardKeep is how long it keeps the answer: a page that follows a run asks for
// the state every few seconds.
const (
	awsDashboardTimeout = 2 * time.Second
	awsDashboardKeep    = 3 * time.Second
)

// dashboardView is what the state says about the control plane of the target: its address,
// whether it answers from this machine, the release that it names on /healthz, and why it
// does not answer. Only the control plane on AWS gives the release and the reason.
type dashboardView struct {
	URL     string
	Up      bool
	Version string
	Error   string
}

// dashboardCheck keeps the last check of the control plane on AWS. Its own lock lets a
// check wait for the network without holding the lock of the server.
type dashboardCheck struct {
	mu      sync.Mutex
	checked time.Time
	view    dashboardView
}

// dashboard describes the control plane of the target of the state. On AWS it is the
// control plane that the installer made, once the installation ended: the wizard calls its
// /healthz from this machine, through the private path into the network, with no AWS
// sign-in. fresh checks again instead of using the answer of the last seconds. On any
// other target it is the control plane on this machine.
func (s *Server) dashboard(ctx context.Context, state State, fresh bool) dashboardView {
	if state.Target != TargetAWS {
		return dashboardView{URL: s.cfg.DashboardURL, Up: s.dashboardUp(ctx)}
	}
	if !state.Installed || state.Result == nil || state.Result.DashboardURL == "" {
		return dashboardView{}
	}
	return s.awsDashboard.check(ctx, state.Result.DashboardURL, fresh)
}

// check returns the answer of the last check of address when it is recent, or checks
// again. A check that the caller cancelled is not kept.
func (d *dashboardCheck) check(ctx context.Context, address string, fresh bool) dashboardView {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !fresh && d.view.URL == address && time.Since(d.checked) < awsDashboardKeep {
		return d.view
	}
	view := dashboardView{URL: address}
	version, err := askHealth(ctx, address)
	if err != nil {
		view.Error = err.Error()
	} else {
		view.Up, view.Version = true, version
	}
	if ctx.Err() == nil {
		d.checked, d.view = time.Now(), view
	}
	return view
}

// askHealth calls /healthz of the control plane at address and returns the release that it
// names, or why it did not answer.
func askHealth(ctx context.Context, address string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, awsDashboardTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address+"/healthz", nil)
	if err != nil {
		return "", fmt.Errorf("the address %s is not valid: %w", address, err)
	}
	response, err := http.DefaultClient.Do(request)
	if errors.Is(err, context.DeadlineExceeded) {
		return "", fmt.Errorf("no answer in %s", awsDashboardTimeout)
	}
	if err != nil {
		var failed *url.Error
		if errors.As(err, &failed) {
			return "", failed.Err
		}
		return "", err
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the load balancer answered HTTP %d", response.StatusCode)
	}
	return response.Header.Get(release.VersionHeader), nil
}
