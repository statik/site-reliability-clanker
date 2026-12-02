package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"regexp"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
)

// instanceUserData is the call of the instance metadata service that reads the user data of
// the instance.
type instanceUserData interface {
	GetUserData(ctx context.Context, in *imds.GetUserDataInput,
		optFns ...func(*imds.Options)) (*imds.GetUserDataOutput, error)
}

// newUserData returns the instance metadata service with IMDSv2 only. It makes no call.
func newUserData() instanceUserData {
	return imds.New(imds.Options{EnableFallback: aws.FalseTernary})
}

// instanceSettings are the settings of one installation on AWS, which the home stack writes
// as JSON into the user data of the instance of the core. The machine image of a release
// holds none of them, so the same image fits every account.
type instanceSettings struct {
	Env           string `json:"env"`
	Region        string `json:"region"`
	ParameterPath string `json:"parameter_path"`
}

// maxUserData is the size limit of user data on EC2.
const maxUserData = 16 << 10

var (
	envNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,22}[a-z0-9]$`)
	regionPattern  = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]+$`)
)

// readInstanceSettings sets the environment, AWS_REGION and CLANKER_PARAMETER_PATH of a
// core that starts with --instance-settings from the user data of its instance, before
// loadParameters reads Parameter Store. A start without the flag changes nothing.
func readInstanceSettings(ctx context.Context, o *options) error {
	if !o.instanceSettings {
		return nil
	}
	if o.cloud != "aws" {
		return fmt.Errorf("--instance-settings reads the user data of an EC2 instance: it "+
			"needs --cloud aws, not %s", o.cloud)
	}
	if o.aws.userData == nil {
		return errors.New("--instance-settings reads the user data of an EC2 instance, " +
			"which a check with --fake-aws does not have")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	settings, err := fetchInstanceSettings(ctx, o.aws.userData())
	if err != nil {
		return err
	}
	if err := os.Setenv(regionEnv, settings.Region); err != nil {
		return fmt.Errorf("set %s from the user data: %w", regionEnv, err)
	}
	if err := os.Setenv(parameterPathEnv, settings.ParameterPath); err != nil {
		return fmt.Errorf("set %s from the user data: %w", parameterPathEnv, err)
	}
	o.env = settings.Env
	slog.Info("settings of the installation read from the user data of the instance",
		"env", settings.Env, "region", settings.Region, "path", settings.ParameterPath)
	return nil
}

// fetchInstanceSettings reads the user data and checks each setting.
func fetchInstanceSettings(ctx context.Context, metadata instanceUserData) (
	instanceSettings, error) {
	out, err := metadata.GetUserData(ctx, &imds.GetUserDataInput{})
	if err != nil {
		return instanceSettings{}, fmt.Errorf("read the user data of the instance from "+
			"IMDSv2: %w. The home stack writes it into the launch template of the core", err)
	}
	defer out.Content.Close()
	data, err := io.ReadAll(io.LimitReader(out.Content, maxUserData+1))
	if err != nil {
		return instanceSettings{}, fmt.Errorf("read the user data of the instance: %w", err)
	}
	var settings instanceSettings
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&settings); err != nil {
		return instanceSettings{}, fmt.Errorf("the user data of the instance is not the "+
			"settings of the home stack, a JSON object with env, region and "+
			"parameter_path: %w", err)
	}
	return settings, settings.check()
}

func (s instanceSettings) check() error {
	switch {
	case !envNamePattern.MatchString(s.Env):
		return fmt.Errorf("the user data of the instance has the environment %q, which is "+
			"not 3 to 24 lowercase letters, digits or hyphens", s.Env)
	case !regionPattern.MatchString(s.Region):
		return fmt.Errorf("the user data of the instance has the region %q, which is not "+
			"the name of a region such as us-west-2", s.Region)
	case !parameterPathPattern.MatchString(s.ParameterPath):
		return fmt.Errorf("the user data of the instance has the parameter path %q, which "+
			"is not a path of Parameter Store such as /src/prod", s.ParameterPath)
	}
	return nil
}
