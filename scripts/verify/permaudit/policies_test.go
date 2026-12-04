package main

import (
	"testing"

	"github.com/statik/site-reliability-clanker/internal/iampolicy"
)

const allowEverything = `{"Statement":{"Effect":"Allow","Action":"*","Resource":"*"}}`

func mustPolicy(t *testing.T, name, text string) iampolicy.Policy {
	t.Helper()
	policy, err := iampolicy.ParsePolicy(name, text)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	return policy
}

// evaluate fails the test on an error of the evaluation.
func evaluate(t *testing.T, role iampolicy.RolePolicies, call iampolicy.Call) iampolicy.Result {
	t.Helper()
	result, err := iampolicy.Evaluate(role, call)
	if err != nil {
		t.Fatal(err)
	}
	return result
}
