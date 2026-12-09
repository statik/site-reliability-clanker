package main

import (
	"context"

	"github.com/statik/site-reliability-clanker/internal/agent"
	"github.com/statik/site-reliability-clanker/internal/gcemetadata"
)

// gceToken returns the token source of the core on Compute Engine: it reads the access
// token of the service account of the instance from the metadata server.
func gceToken(metadata gcemetadata.Reader) agent.TokenSource {
	return func(ctx context.Context) (string, error) {
		token, err := metadata.Token(ctx)
		if err != nil {
			return "", err
		}
		return token.AccessToken, nil
	}
}
