package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/teardown"
)

// clusterLayer is the layer that holds the cluster.
const clusterLayer = "20-cluster"

// clusterSteps are the steps of a teardown in the cluster around the destroy of the layer
// 40-platform (#191). Before it, the pods that an application started and that still mount
// the claim of a pack end, so that the destroy of the claim does not wait on them. After
// it, the load balancers of the Services and the cloud volumes of the released claims are
// gone, before 30-data removes the file system and 20-cluster the cluster that their
// controllers need.
type clusterSteps struct {
	// client returns a client of the cluster. Nil: the environment has no cluster.
	client  func(context.Context) (*teardown.Client, error)
	out     io.Writer
	timeout time.Duration
}

// before runs the step before the destroy of a layer.
func (s clusterSteps) before(ctx context.Context, layer string) error {
	if layer != pack.TargetsLayer || s.client == nil {
		return nil
	}
	fmt.Fprintf(s.out, "\nBefore the destroy of %s: stopping the pods that still mount the "+
		"claim of a pack.\n", layer)
	c, err := s.client(ctx)
	if err != nil {
		return fmt.Errorf("reach the cluster before the destroy of %s: %w", layer, err)
	}
	return c.ReleaseClaims(ctx, s.timeout, s.out)
}

// after runs the step after the destroy of a layer.
func (s clusterSteps) after(ctx context.Context, layer string) error {
	if layer != pack.TargetsLayer || s.client == nil {
		return nil
	}
	fmt.Fprintf(s.out, "\nAfter the destroy of %s: removing the load balancers and the "+
		"volumes that the cluster made in the cloud.\n", layer)
	c, err := s.client(ctx)
	if err != nil {
		return fmt.Errorf("reach the cluster after the destroy of %s: %w", layer, err)
	}
	return c.ReleaseCloudResources(ctx, s.timeout, s.out)
}

// localSteps returns the steps of a local environment, with its administrator kubeconfig.
// Without one the environment has no cluster.
func localSteps(admin []byte, out io.Writer) clusterSteps {
	steps := clusterSteps{out: out, timeout: teardownTimeout}
	if len(admin) > 0 {
		steps.client = func(context.Context) (*teardown.Client, error) {
			return teardown.FromKubeconfig(admin)
		}
	}
	return steps
}

// awsSteps returns the steps of an environment on AWS. The client reads the cluster from
// the outputs of 20-cluster, which clusterOutputs prints, and signs with the session of the
// operator.
func (t awsTarget) awsSteps(found survey,
	clusterOutputs func(context.Context) ([]byte, error)) clusterSteps {
	steps := clusterSteps{out: t.out, timeout: teardownTimeout}
	if found.resources[clusterLayer] == 0 {
		return steps
	}
	var client *teardown.Client
	steps.client = func(ctx context.Context) (*teardown.Client, error) {
		if client != nil {
			return client, nil
		}
		printed, err := clusterOutputs(ctx)
		if err != nil {
			return nil, fmt.Errorf("read the outputs of %s: %w", clusterLayer, err)
		}
		cluster, err := eksFromOutputs(printed, t.o.region)
		if err != nil {
			return nil, err
		}
		cfg, err := t.session.SDKConfig(ctx)
		if err != nil {
			return nil, err
		}
		client, err = cluster.client(ctx, &cfg)
		return client, err
	}
	return steps
}

// eksFromOutputs reads the cluster from what `tofu output -json` printed for 20-cluster.
func eksFromOutputs(printed []byte, region string) (eksCluster, error) {
	var outputs map[string]struct {
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(printed, &outputs); err != nil {
		return eksCluster{}, fmt.Errorf("decode the outputs of %s: %w", clusterLayer, err)
	}
	text := func(name string) string {
		var value string
		if err := json.Unmarshal(outputs[name].Value, &value); err != nil {
			return ""
		}
		return value
	}
	cluster := eksCluster{name: text("cluster_name"), region: region,
		server: text("cluster_endpoint"), caData: text("cluster_certificate_authority_data")}
	if cluster.name == "" {
		return eksCluster{}, fmt.Errorf("the outputs of %s have no cluster_name", clusterLayer)
	}
	return cluster, nil
}
