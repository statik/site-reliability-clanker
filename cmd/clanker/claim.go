package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"

	"github.com/statik/site-reliability-clanker/internal/ekstoken"
	"github.com/statik/site-reliability-clanker/internal/teardown"
)

const claimUsage = "usage: clanker claim release --namespace NAME --claim NAME " +
	"[--timeout 5m] [--eks-cluster NAME --region NAME --server URL --ca-data BASE64]"

// teardownTimeout is how long each step of the teardown in a cluster waits.
const teardownTimeout = 5 * time.Minute

// claimRelease is what `clanker claim release` releases, and where.
type claimRelease struct {
	claim   teardown.Claim
	timeout time.Duration
	eks     eksCluster
}

// runClaim is `clanker claim release`: the destroy-time step of the module
// modules/shared/platform/pack/claim, which OpenTofu runs before it destroys the shared
// claim of a pack. It deletes the pods that still mount the claim and waits until none
// does. With --eks-cluster it signs its requests with the AWS credentials of its
// environment, as `clanker eks token` does; without it, it reads the kubeconfig in
// KUBE_CONFIG_PATH, which the runner gives each job.
func runClaim(ctx context.Context, args []string, out io.Writer) error {
	release, err := parseClaimRelease(args)
	if err != nil {
		return err
	}
	var client *teardown.Client
	if release.eks.name != "" {
		client, err = release.eks.client(ctx, nil)
	} else {
		client, err = kubeconfigClient(os.Getenv("KUBE_CONFIG_PATH"))
	}
	if err != nil {
		return err
	}
	return client.ReleaseClaim(ctx, release.claim, release.timeout, out)
}

func parseClaimRelease(args []string) (claimRelease, error) {
	if len(args) == 0 || args[0] != "release" {
		return claimRelease{}, errors.New(claimUsage)
	}
	flags := flag.NewFlagSet("clanker claim release", flag.ContinueOnError)
	var r claimRelease
	flags.StringVar(&r.claim.Namespace, "namespace", "", "namespace of the claim")
	flags.StringVar(&r.claim.Name, "claim", "", "name of the claim")
	flags.DurationVar(&r.timeout, "timeout", teardownTimeout, "how long to wait for the pods")
	flags.StringVar(&r.eks.name, "eks-cluster", "", "name of the EKS cluster")
	flags.StringVar(&r.eks.region, "region", "", "AWS region of the EKS cluster")
	flags.StringVar(&r.eks.server, "server", "", "API server URL of the EKS cluster")
	flags.StringVar(&r.eks.caData, "ca-data", "", "certificate authority of the EKS cluster, "+
		"PEM in base64")
	if err := flags.Parse(args[1:]); err != nil {
		return claimRelease{}, err
	}
	if r.claim.Namespace == "" || r.claim.Name == "" || r.timeout <= 0 || flags.NArg() > 0 {
		return claimRelease{}, errors.New(claimUsage)
	}
	return r, nil
}

// eksCluster is an EKS cluster as the outputs of 20-cluster name it.
type eksCluster struct {
	name   string
	region string
	server string
	caData string
}

// client returns a client of the cluster that signs with the AWS configuration cfg, or
// with the configuration of the environment when cfg is nil.
func (e eksCluster) client(ctx context.Context, cfg *aws.Config) (*teardown.Client, error) {
	if e.region == "" || e.server == "" || e.caData == "" {
		return nil, fmt.Errorf("the EKS cluster %q needs its region, its API server and its "+
			"certificate authority", e.name)
	}
	if cfg == nil {
		loaded, err := config.LoadDefaultConfig(ctx, config.WithRegion(e.region))
		if err != nil {
			return nil, fmt.Errorf("read the AWS configuration for the token of the EKS "+
				"cluster %s: %w", e.name, err)
		}
		cfg = &loaded
	}
	token := func(ctx context.Context) (string, error) {
		return ekstoken.Token(ctx, *cfg, e.name)
	}
	return teardown.ForEKS(e.server, e.caData, token)
}

// kubeconfigClient returns a client of the cluster of the kubeconfig at path.
func kubeconfigClient(path string) (*teardown.Client, error) {
	if path == "" {
		return nil, errors.New("no kubeconfig: set KUBE_CONFIG_PATH, or name an EKS cluster " +
			"with --eks-cluster")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the kubeconfig %s: %w", path, err)
	}
	return teardown.FromKubeconfig(data)
}
