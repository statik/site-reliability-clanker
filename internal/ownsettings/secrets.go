package ownsettings

import (
	"context"

	secretmanager "google.golang.org/api/secretmanager/v1"

	"github.com/statik/site-reliability-clanker/internal/gcpsecrets"
)

// Secrets keeps the settings on Google Cloud, as versions of the secrets
// clanker-<env>-<NAME>, such as clanker-prod-CLANKER_SLACK_BOT_TOKEN. The home stack makes
// the three secrets with no version. The service account of the core reads them, and may
// add, list and destroy their versions, and those of no other secret.
//
// A Put keeps the versions before it. Clear destroys each version, so that the secret has
// no enabled version and the core starts without the setting. Secret Manager then holds no
// earlier value either.
type Secrets struct {
	Service *secretmanager.Service
	Project string
	Env     string
}

func (s Secrets) setting(name string) gcpsecrets.Setting {
	return gcpsecrets.Setting{Project: s.Project, Env: s.Env, Name: name}
}

// Put adds value as a new version of the secret of the setting name, when the latest
// version holds another value.
func (s Secrets) Put(ctx context.Context, name, value string) error {
	if err := checkValue(name, value); err != nil {
		return err
	}
	_, err := gcpsecrets.Write(ctx, s.Service, s.setting(name), []byte(value))
	return hide(err, value)
}

// Clear destroys each version of the secret of the setting name.
func (s Secrets) Clear(ctx context.Context, name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	_, err := gcpsecrets.DestroyVersions(ctx, s.Service, s.setting(name))
	return err
}
