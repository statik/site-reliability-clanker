package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/aws/aws-sdk-go-v2/config"

	"github.com/statik/site-reliability-clanker/internal/ekstoken"
)

const (
	eksUsage = "usage: clanker eks token --cluster NAME --region NAME\n" +
		"       " + removeGP2Usage
	removeGP2Usage = "clanker eks remove-gp2 --cluster NAME --region NAME --server URL " +
		"--ca-data BASE64"
)

// runEKS is `clanker eks token`: the exec plugin of Kubernetes that gives the token of an
// EKS cluster, in place of `aws eks get-token`. The kubernetes and helm providers of the
// layers on AWS run it, and so does kubectl with a kubeconfig of the access broker. It signs
// with the AWS credentials of its environment, as the AWS SDK finds them: the keys of the
// job, or the profile of the installer. It prints the ExecCredential and nothing else on
// standard output.
func runEKS(ctx context.Context, args []string, out io.Writer) error {
	if len(args) > 0 && args[0] == "remove-gp2" {
		return runRemoveGP2(ctx, args[1:], out)
	}
	if len(args) == 0 || args[0] != "token" {
		return errors.New(eksUsage)
	}
	cluster, region, err := eksTokenFlags(args[1:])
	if err != nil {
		return err
	}
	return printEKSToken(ctx, cluster, region, out)
}

// printEKSToken signs the token of the cluster and writes the ExecCredential to out.
func printEKSToken(ctx context.Context, cluster, region string, out io.Writer) error {
	version, err := ekstoken.APIVersion(os.Getenv("KUBERNETES_EXEC_INFO"))
	if err != nil {
		return err
	}
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
	if err != nil {
		return fmt.Errorf("read the AWS configuration for the token of the EKS cluster %s: %w",
			cluster, err)
	}
	token, err := ekstoken.Token(ctx, cfg, cluster)
	if err != nil {
		return fmt.Errorf("%w. Give the credentials in the environment: AWS_ACCESS_KEY_ID and "+
			"AWS_SECRET_ACCESS_KEY, or a profile in AWS_PROFILE", err)
	}
	credential, err := ekstoken.ExecCredential(version, token, time.Now().Add(ekstoken.Lifetime))
	if err != nil {
		return err
	}
	if _, err := out.Write(credential); err != nil {
		return fmt.Errorf("print the ExecCredential: %w", err)
	}
	return nil
}

// eksTokenFlags reads the flags of `clanker eks token`: the cluster and its region.
func eksTokenFlags(args []string) (cluster, region string, err error) {
	flags := flag.NewFlagSet("clanker eks token", flag.ContinueOnError)
	clusterFlag := flags.String("cluster", "", "name of the EKS cluster")
	regionFlag := flags.String("region", "", "AWS region of the cluster")
	if err := flags.Parse(args); err != nil {
		return "", "", err
	}
	if *clusterFlag == "" || *regionFlag == "" || flags.NArg() > 0 {
		return "", "", errors.New(eksUsage)
	}
	return *clusterFlag, *regionFlag, nil
}

// runRemoveGP2 is `clanker eks remove-gp2`: the step of 30-data on AWS that deletes the
// StorageClass gp2 that EKS makes in a new cluster, unless a volume or a claim names it
// (#398). It signs its requests with the AWS credentials of its environment, as `clanker
// eks token` does.
func runRemoveGP2(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("clanker eks remove-gp2", flag.ContinueOnError)
	var cluster eksCluster
	flags.StringVar(&cluster.name, "cluster", "", "name of the EKS cluster")
	flags.StringVar(&cluster.region, "region", "", "AWS region of the cluster")
	flags.StringVar(&cluster.server, "server", "", "API server URL of the cluster")
	flags.StringVar(&cluster.caData, "ca-data", "", "certificate authority of the cluster, "+
		"PEM in base64")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if cluster.name == "" || flags.NArg() > 0 {
		return errors.New("usage: " + removeGP2Usage)
	}
	client, err := cluster.client(ctx, nil)
	if err != nil {
		return err
	}
	return client.RemoveEKSDefaultClass(ctx, out)
}
