package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/gcemetadata"
	"github.com/statik/site-reliability-clanker/internal/gcpsecrets"
	"github.com/statik/site-reliability-clanker/internal/ownsettings"
)

// startWithSettings reads the settings of the environment from Secret Manager into the
// environment of the core, as loadParameters does from Parameter Store on AWS. When a read
// fails it stands by with the reason. With the settings read, it starts the relay of the
// tunnel, whose two settings are secrets too, and the control plane behind front, which
// starts its runners on Cloud Run with the metadata server of the instance. Without the
// settings of the runners (gcpNoRunner) the control plane serves the dashboard, the API, the
// forge and the sign-in, and each step that needs a runner fails with the reason.
func (s gcpStandby) startWithSettings(ctx context.Context, o options,
	instance gcemetadata.Instance, front *httpFront, gate *startGate,
	reasons []string) error {
	env, err := s.loadSettings(ctx, o, instance)
	if err != nil {
		slog.Error(gcpNoSettingsLine, "error", err)
		return s.standBy(ctx, front, gate, strings.Join(append(reasons, err.Error()), "; "))
	}
	stopRelay, err := startRelay(ctx, os.Getenv)
	if err != nil {
		return err
	}
	defer stopRelay()
	o.env = env
	service, err := gcpsecrets.NewService(ctx, s.metadata.TokenSource(ctx), s.secretsURL)
	if err != nil {
		return err
	}
	o.gcp = gcpAPIs{metadata: s.metadata, endpoints: s.endpoints,
		settings: ownsettings.Secrets{Service: service, Project: instance.Project, Env: env}}
	slog.Info(gcpStartsLine, "env", env)
	return runControlPlane(ctx, o, front, gate)
}

// loadSettings puts the settings of the environment into the environment of the core, before
// any part of the core reads a setting, and returns the name of the environment. A secret
// replaces a variable that is set already. The token for Secret Manager is the one of the
// service account of the instance.
func (s gcpStandby) loadSettings(ctx context.Context, o options,
	instance gcemetadata.Instance) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, s.settingsFor)
	defer cancel()
	env, err := s.environment(ctx, o)
	if err != nil {
		return "", err
	}
	source := s.metadata.TokenSource(ctx)
	if _, err := source.Token(); err != nil {
		return "", fmt.Errorf("%w. The instance needs a service account with the access "+
			"scope cloud-platform", err)
	}
	service, err := gcpsecrets.NewService(ctx, source, s.secretsURL)
	if err != nil {
		return "", err
	}
	settings, err := gcpsecrets.Load(ctx, service, instance.Project, env)
	if err != nil {
		return "", err
	}
	return env, applySettings(settings, instance.Project, env)
}

// environment returns the name of the environment: --env, or else the attribute
// clanker-env of the instance.
func (s gcpStandby) environment(ctx context.Context, o options) (string, error) {
	if o.env != "local" {
		return o.env, nil
	}
	env, err := s.metadata.Get(ctx, "instance/attributes/"+gcpEnvAttribute)
	if errors.Is(err, gcemetadata.ErrNotFound) {
		return "", fmt.Errorf("the core does not know its environment: set the attribute "+
			"%s of the instance, or start the core with --env", gcpEnvAttribute)
	}
	if err != nil {
		return "", fmt.Errorf("read the attribute %s of the instance: %w", gcpEnvAttribute, err)
	}
	return env, nil
}

// applySettings sets each setting as a variable of the core and logs the names, never the
// values. A setting that the core writes itself and that is empty is not set.
func applySettings(settings map[string]string, project, env string) error {
	names := make([]string, 0, len(settings))
	for name := range settings {
		if strings.HasPrefix(name, testSettingPrefix) {
			return fmt.Errorf("the secret %s%s is for the checks only, and Secret Manager "+
				"cannot give it: remove the secret", gcpsecrets.Prefix(env), name)
		}
	}
	for name, value := range settings {
		if ownsettings.NotSet(name, value) {
			continue
		}
		if err := os.Setenv(name, value); err != nil {
			return fmt.Errorf("set %s from Secret Manager: %w", name, err)
		}
		names = append(names, name)
	}
	sort.Strings(names)
	slog.Info(gcpSettingsLine, "project", project, "env", env, "names", names)
	return nil
}
