package awssso

import (
	"context"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
)

// MinLifetime is the shortest time that the credentials of Retrieve still last. A program,
// such as an apply of OpenTofu, keeps the credentials that it started with, so each start
// gets credentials for at least this long. A role of IAM Identity Center gives credentials
// for an hour or more.
const MinLifetime = 45 * time.Minute

// Role gives the credentials of one role in one account through a sign-in. It is an
// aws.CredentialsProvider. No text form shows the credentials.
type Role struct {
	Account string
	Name    string

	mu    sync.Mutex
	token *Token
	keys  aws.Credentials
}

// Role returns the role of an account for this sign-in.
func (t *Token) Role(account, name string) *Role {
	return &Role{Account: account, Name: name, token: t}
}

// String names the role without its credentials.
func (r *Role) String() string { return "the role " + r.Name + " in the account " + r.Account }

// GoString names the role without its credentials.
func (r *Role) GoString() string { return r.String() }

// Use replaces the sign-in of the role with a new one, after the person signed in again.
// The credentials of the old one are dropped.
func (r *Role) Use(token *Token) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.token, r.keys = token, aws.Credentials{}
}

// Invalidate drops the held credentials, so that the next Retrieve gets new ones: AWS
// refused them although they had not ended by the clock of this machine.
func (r *Role) Invalidate() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.keys = aws.Credentials{}
}

// Retrieve returns credentials that last at least MinLifetime. It gets new ones from the
// portal when the held ones end sooner. When the sign-in has ended, it fails with
// ErrSignInEnded until Use gives the role a new sign-in.
func (r *Role) Retrieve(ctx context.Context) (aws.Credentials, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.keys.HasKeys() && r.token.clients.now().Add(MinLifetime).Before(r.keys.Expires) {
		return r.keys, nil
	}
	keys, err := r.token.credentials(ctx, r.Account, r.Name)
	if err != nil {
		return aws.Credentials{}, err
	}
	r.keys = keys
	return keys, nil
}
