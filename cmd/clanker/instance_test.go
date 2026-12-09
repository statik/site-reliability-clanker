package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
)

// metadataService stands in for IMDSv2 of an instance: a token for a PUT, and the user data
// for a GET with that token.
func metadataService(t *testing.T, userData string, status int) instanceUserData {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/latest/api/token":
			w.Header().Set("X-Aws-Ec2-Metadata-Token-Ttl-Seconds", "21600")
			w.Write([]byte("fixture-token")) //nolint:errcheck // a failed write fails the call
		case r.Method == http.MethodGet && r.URL.Path == "/latest/user-data" &&
			r.Header.Get("X-Aws-Ec2-Metadata-Token") == "fixture-token":
			w.WriteHeader(status)
			w.Write([]byte(userData)) //nolint:errcheck // a failed write fails the call
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return imds.New(imds.Options{Endpoint: server.URL, EnableFallback: aws.FalseTernary})
}

func instanceOptions(metadata instanceUserData) options {
	return options{cloud: "aws", env: "local", instanceSettings: true,
		aws: awsAPIs{userData: func() instanceUserData { return metadata }}}
}

func TestTheCoreReadsTheSettingsOfItsInstallationFromTheUserData(t *testing.T) {
	t.Setenv(regionEnv, "")
	t.Setenv(parameterPathEnv, "")
	o := instanceOptions(metadataService(t,
		`{"env":"test-env","region":"eu-west-1","parameter_path":"/src/test-env"}`, http.StatusOK))
	if err := readInstanceSettings(context.Background(), &o); err != nil {
		t.Fatal(err)
	}
	if o.env != "test-env" || os.Getenv(regionEnv) != "eu-west-1" ||
		os.Getenv(parameterPathEnv) != "/src/test-env" {
		t.Fatalf("env = %q, %s = %q, %s = %q", o.env, regionEnv, os.Getenv(regionEnv),
			parameterPathEnv, os.Getenv(parameterPathEnv))
	}
}

func TestTheCoreReadsNoUserDataWithoutTheFlag(t *testing.T) {
	o := options{cloud: "aws", env: "prod"}
	if err := readInstanceSettings(context.Background(), &o); err != nil || o.env != "prod" {
		t.Fatalf("env = %q, %v", o.env, err)
	}
}

func TestTheCoreRefusesUserDataThatIsNotTheSettingsOfTheHomeStack(t *testing.T) {
	cases := map[string]struct {
		data   string
		status int
		want   string
	}{
		"no user data": {"", http.StatusNotFound, "read the user data of the instance from " +
			"IMDSv2"},
		"not JSON": {"#!/bin/sh", http.StatusOK, "not the settings of the home stack"},
		"another field": {`{"env":"prod","region":"us-west-2","parameter_path":"/src/prod",` +
			`"secret":"x"}`, http.StatusOK, "unknown field"},
		"an environment with capitals": {`{"env":"Prod","region":"us-west-2",` +
			`"parameter_path":"/src/prod"}`, http.StatusOK, "the environment \"Prod\""},
		"no region": {`{"env":"prod","parameter_path":"/src/prod"}`, http.StatusOK,
			"the region \"\""},
		"a relative path": {`{"env":"prod","region":"us-west-2","parameter_path":"src/prod"}`,
			http.StatusOK, "the parameter path \"src/prod\""},
		"too large": {`{"env":"` + strings.Repeat("a", maxUserData) + `"}`, http.StatusOK,
			"not the settings of the home stack"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			o := instanceOptions(metadataService(t, c.data, c.status))
			err := readInstanceSettings(context.Background(), &o)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want one with %q", err, c.want)
			}
			if o.env != "local" {
				t.Errorf("env = %q after a refusal", o.env)
			}
		})
	}
}

func TestInstanceSettingsNeedAnInstanceOnAWS(t *testing.T) {
	local := instanceOptions(nil)
	local.cloud = "local"
	if err := readInstanceSettings(context.Background(), &local); err == nil ||
		!strings.Contains(err.Error(), "needs --cloud aws") {
		t.Fatalf("on the local cloud: %v", err)
	}
	fake := options{cloud: "aws", instanceSettings: true}
	if err := readInstanceSettings(context.Background(), &fake); err == nil ||
		!strings.Contains(err.Error(), "--fake-aws") {
		t.Fatalf("with the stand-ins of the checks: %v", err)
	}
}
