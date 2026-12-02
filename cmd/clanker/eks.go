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

const eksUsage = "usage: clanker eks token --cluster NAME --region NAME"

// runEKS is `clanker eks token`: the exec plugin of Kubernetes that gives the token of an
// EKS cluster, in place of `aws eks get-token`. The kubernetes and helm providers of the
// layers on AWS run it, and so does kubectl with a kubeconfig of the access broker. It signs
// with the AWS credentials of its environment, as the AWS SDK finds them: the keys of the
// job, or the profile of the installer. It prints the ExecCredential and nothing else on
// standard output.
func runEKS(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 || args[0] != "token" {
		return errors.New(eksUsage)
	}
	flags := flag.NewFlagSet("clanker eks token", flag.ContinueOnError)
	cluster := flags.String("cluster", "", "name of the EKS cluster")
	region := flags.String("region", "", "AWS region of the cluster")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if *cluster == "" || *region == "" || flags.NArg() > 0 {
		return errors.New(eksUsage)
	}
	version, err := ekstoken.APIVersion(os.Getenv("KUBERNETES_EXEC_INFO"))
	if err != nil {
		return err
	}
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(*region))
	if err != nil {
		return fmt.Errorf("read the AWS configuration for the token of the EKS cluster %s: %w",
			*cluster, err)
	}
	token, err := ekstoken.Token(ctx, cfg, *cluster)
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
