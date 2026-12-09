package awstest

import (
	"encoding/base64"
	"time"
)

// RepositoryImage is an image of an ECR repository: a tag and its digest, or a digest
// without a tag.
type RepositoryImage struct {
	Tag    string
	Digest string
}

func init() {
	register("ecr", map[string]handler{
		"GetAuthorizationToken": (*Account).getAuthorizationToken,
		"DescribeImages":        (*Account).describeRepositoryImages,
		"ListImages":            (*Account).listRepositoryImages,
	})
}

// getAuthorizationToken answers the token of the registry for the user AWS, in base64 as
// ECR gives it.
func (a *Account) getAuthorizationToken(req *request) (any, error) {
	token := base64.StdEncoding.EncodeToString([]byte("AWS:" + a.RegistryToken))
	return map[string]any{"authorizationData": []any{map[string]any{
		"authorizationToken": token,
		"expiresAt":          float64(time.Now().Add(12 * time.Hour).Unix()),
		"proxyEndpoint": "https://" + a.accountID() + ".dkr.ecr." + req.Region +
			".amazonaws.com"}}}, nil
}

// repository returns the images of a repository of the account.
func (a *Account) repository(name string) ([]RepositoryImage, error) {
	images, found := a.Repositories[name]
	if !found && !a.AllRepositories {
		return nil, &Error{Code: "RepositoryNotFoundException", Message: "The repository " +
			"with name '" + name + "' does not exist in the registry with id '" +
			a.accountID() + "'"}
	}
	return images, nil
}

// describeRepositoryImages answers the images of a repository that a call names by tag
// or by digest.
func (a *Account) describeRepositoryImages(req *request) (any, error) {
	name := req.str("repositoryName")
	images, err := a.repository(name)
	if err != nil {
		return nil, err
	}
	ids, _ := req.body["imageIds"].([]any)
	details := []map[string]any{}
	for _, id := range ids {
		wanted, _ := id.(map[string]any)
		tag, _ := wanted["imageTag"].(string)
		digest, _ := wanted["imageDigest"].(string)
		found := false
		for _, image := range images {
			if (tag != "" && image.Tag == tag) || (digest != "" && image.Digest == digest) {
				details = append(details, map[string]any{"repositoryName": name,
					"imageDigest": image.Digest, "imageTags": []string{image.Tag}})
				found = true
				break
			}
		}
		if !found {
			return nil, &Error{Code: "ImageNotFoundException", Message: "The image with " +
				"imageId " + tag + digest + " does not exist within the repository " + name}
		}
	}
	return map[string]any{"imageDetails": details}, nil
}

func (a *Account) listRepositoryImages(req *request) (any, error) {
	images, err := a.repository(req.str("repositoryName"))
	if err != nil {
		return nil, err
	}
	ids := []map[string]any{}
	for _, image := range images {
		ids = append(ids, map[string]any{"imageDigest": image.Digest, "imageTag": image.Tag})
	}
	items, next, err := page(ids, req.str("nextToken"), a.pageSize())
	return map[string]any{"imageIds": items, "nextToken": optional(next)}, err
}
