package main

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/statik/site-reliability-clanker/internal/agent"
)

// gceTokenKey is the path of the access token of the service account of the instance.
const gceTokenKey = "instance/service-accounts/default/token"

// gceToken returns the token source of the core on Compute Engine: it reads the access
// token of the service account of the instance from the metadata server.
func gceToken(standby gcpStandby) agent.TokenSource {
	return func(ctx context.Context) (string, error) {
		raw, err := standby.metadata(ctx, gceTokenKey)
		if err != nil {
			return "", fmt.Errorf("read the access token from the metadata server: %w", err)
		}
		var token struct {
			AccessToken string `json:"access_token"`
		}
		if err := json.Unmarshal([]byte(raw), &token); err != nil {
			return "", fmt.Errorf("decode the access token of the metadata server: %w", err)
		}
		return token.AccessToken, nil
	}
}
