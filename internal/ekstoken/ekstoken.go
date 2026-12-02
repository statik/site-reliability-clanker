// Package ekstoken makes the bearer token of an EKS cluster, as `aws eks get-token` makes
// it, and the ExecCredential that a Kubernetes client reads from an exec plugin. The token
// is a presigned STS GetCallerIdentity request: EKS sends the request to STS and learns who
// signed it. To make a token calls no AWS API.
package ekstoken

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

const (
	// Prefix starts each token. The rest is the presigned URL in base64url without padding.
	Prefix = "k8s-aws-v1."
	// ClusterHeader names the cluster in the signed request, so that a token of one cluster
	// does not work for another.
	ClusterHeader = "x-k8s-aws-id"
	// presignSeconds is the X-Amz-Expires of the request, as the AWS CLI gives it. STS
	// ignores it: EKS takes a token for 15 minutes after its X-Amz-Date.
	presignSeconds = 60
	// Lifetime is how long a client keeps a token: one minute less than the 15 minutes of
	// EKS, as the AWS CLI says. The client then asks the plugin again.
	Lifetime = 14 * time.Minute
)

// The versions of the ExecCredential that a client can ask for.
const (
	VersionV1Beta1 = "client.authentication.k8s.io/v1beta1"
	VersionV1      = "client.authentication.k8s.io/v1"
)

// Token returns the token of the EKS cluster, signed with the credentials of cfg for the
// STS endpoint of the region of cfg.
func Token(ctx context.Context, cfg aws.Config, cluster string) (string, error) {
	if cluster == "" {
		return "", errors.New("name the EKS cluster of the token")
	}
	if cfg.Region == "" {
		return "", fmt.Errorf("name the region of the EKS cluster %s", cluster)
	}
	if cfg.Credentials == nil {
		return "", fmt.Errorf("the token of the EKS cluster %s needs AWS credentials, and "+
			"there are none", cluster)
	}
	if _, err := cfg.Credentials.Retrieve(ctx); err != nil {
		return "", fmt.Errorf("get AWS credentials for the token of the EKS cluster %s: %w",
			cluster, err)
	}
	presigner := sts.NewPresignClient(sts.NewFromConfig(cfg))
	request, err := presigner.PresignGetCallerIdentity(ctx, &sts.GetCallerIdentityInput{},
		func(o *sts.PresignOptions) {
			o.ClientOptions = append(o.ClientOptions, func(s *sts.Options) {
				// The signer signs the cluster header and moves X-Amz-Expires into the query.
				s.APIOptions = append(s.APIOptions,
					smithyhttp.SetHeaderValue(ClusterHeader, cluster),
					smithyhttp.SetHeaderValue("X-Amz-Expires", strconv.Itoa(presignSeconds)))
			})
		})
	if err != nil {
		return "", fmt.Errorf("sign the token of the EKS cluster %s: %w", cluster, err)
	}
	return Prefix + base64.RawURLEncoding.EncodeToString([]byte(request.URL)), nil
}

// APIVersion returns the version of the ExecCredential that a client asks for in
// KUBERNETES_EXEC_INFO. An empty text asks for v1beta1, as the AWS CLI reads it.
func APIVersion(execInfo string) (string, error) {
	if execInfo == "" {
		return VersionV1Beta1, nil
	}
	var info struct {
		APIVersion string `json:"apiVersion"`
	}
	if err := json.Unmarshal([]byte(execInfo), &info); err != nil {
		return "", fmt.Errorf("KUBERNETES_EXEC_INFO is not JSON: %w", err)
	}
	switch info.APIVersion {
	case VersionV1Beta1, VersionV1:
		return info.APIVersion, nil
	default:
		return "", fmt.Errorf("KUBERNETES_EXEC_INFO asks for the ExecCredential version %q. "+
			"Give %s or %s as the apiVersion of the exec section", info.APIVersion,
			VersionV1Beta1, VersionV1)
	}
}

// ExecCredential returns the JSON of an ExecCredential of the version with the token,
// which the client keeps until expires.
func ExecCredential(version, token string, expires time.Time) ([]byte, error) {
	credential := map[string]any{
		"kind":       "ExecCredential",
		"apiVersion": version,
		"spec":       map[string]any{},
		"status": map[string]any{
			"expirationTimestamp": expires.UTC().Format(time.RFC3339),
			"token":               token,
		},
	}
	text, err := json.Marshal(credential)
	if err != nil {
		return nil, fmt.Errorf("encode the ExecCredential: %w", err)
	}
	return append(text, '\n'), nil
}
