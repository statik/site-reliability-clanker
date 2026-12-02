package awssso

import (
	"bufio"
	"crypto/sha1" //nolint:gosec // The AWS command line names its cache files by SHA-1.
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// ConfigPath returns the path of the AWS configuration file: AWS_CONFIG_FILE, or
// ~/.aws/config.
func ConfigPath() (string, error) {
	if path := os.Getenv("AWS_CONFIG_FILE"); path != "" {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find the home directory: %w", err)
	}
	return filepath.Join(home, ".aws", "config"), nil
}

// CredentialsPath returns the path of the AWS credentials file:
// AWS_SHARED_CREDENTIALS_FILE, or ~/.aws/credentials.
func CredentialsPath() (string, error) {
	if path := os.Getenv("AWS_SHARED_CREDENTIALS_FILE"); path != "" {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find the home directory: %w", err)
	}
	return filepath.Join(home, ".aws", "credentials"), nil
}

// section is one section of the AWS configuration file, with its keys in lowercase. header
// is the text between the brackets.
type section struct {
	header string
	kind   string
	name   string
	keys   map[string]string
}

// readSections reads the sections of an AWS configuration file: [default], [profile NAME]
// and [sso-session NAME]. A file that does not exist has none.
func readSections(path string) ([]section, error) {
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the AWS configuration %s: %w", path, err)
	}
	defer file.Close()
	sections := []section{}
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		switch {
		case line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";"):
		case strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]"):
			header := strings.TrimSpace(strings.Trim(line, "[]"))
			fields := strings.Fields(header)
			next := section{header: header, keys: map[string]string{}}
			if len(fields) > 0 {
				next.kind, next.name = fields[0], strings.Join(fields[1:], " ")
			}
			sections = append(sections, next)
		case len(sections) > 0:
			key, value, found := strings.Cut(line, "=")
			if found {
				sections[len(sections)-1].keys[strings.ToLower(strings.TrimSpace(key))] =
					strings.TrimSpace(value)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read the AWS configuration %s: %w", path, err)
	}
	return sections, nil
}

// Configured returns the access portals that the AWS configuration file names: in
// [sso-session] sections, in profiles with sso_start_url, and in the profiles of Granted
// with granted_sso_start_url. Each start URL comes once, with the first region found for
// it.
func Configured(path string) ([]Portal, error) {
	sections, err := readSections(path)
	if err != nil {
		return nil, err
	}
	portals := []Portal{}
	add := func(portal Portal) {
		if portal.StartURL == "" || portal.Region == "" {
			return
		}
		for index, known := range portals {
			if known.StartURL == portal.StartURL {
				if known.Session == "" {
					portals[index].Session = portal.Session
				}
				return
			}
		}
		portals = append(portals, portal)
	}
	for _, one := range sections {
		if one.kind == "sso-session" {
			add(Portal{StartURL: one.keys["sso_start_url"], Region: one.keys["sso_region"],
				Session: one.name})
		}
	}
	for _, one := range sections {
		add(Portal{StartURL: one.keys["sso_start_url"], Region: one.keys["sso_region"]})
		add(Portal{StartURL: one.keys["granted_sso_start_url"],
			Region: one.keys["granted_sso_region"]})
	}
	slices.SortStableFunc(portals, func(a, b Portal) int {
		return strings.Compare(a.StartURL, b.StartURL)
	})
	return portals, nil
}

// ProfilePortal returns the access portal of a profile of the AWS configuration file that
// signs in with IAM Identity Center: the portal of its sso_session, or its own
// sso_start_url and sso_region. It reports false for a profile that does not, or that the
// file does not have.
func ProfilePortal(path, profile string) (Portal, bool, error) {
	sections, err := readSections(path)
	if err != nil {
		return Portal{}, false, err
	}
	for _, one := range sections {
		named := (one.kind == "profile" && one.name == profile) ||
			(one.header == "default" && profile == "default")
		if !named {
			continue
		}
		if session := one.keys["sso_session"]; session != "" {
			return sessionPortal(sections, session)
		}
		portal := Portal{StartURL: one.keys["sso_start_url"], Region: one.keys["sso_region"]}
		return portal, portal.StartURL != "" && portal.Region != "", nil
	}
	return Portal{}, false, nil
}

// sessionPortal returns the portal of an [sso-session] section.
func sessionPortal(sections []section, name string) (Portal, bool, error) {
	for _, one := range sections {
		if one.kind == "sso-session" && one.name == name {
			portal := Portal{StartURL: one.keys["sso_start_url"],
				Region: one.keys["sso_region"], Session: name}
			return portal, portal.StartURL != "" && portal.Region != "", nil
		}
	}
	return Portal{}, false, fmt.Errorf("the AWS configuration names the sso-session %s, "+
		"and has no section [sso-session %s]", name, name)
}

// Profiles returns the names of the profiles of the AWS configuration file and of the
// credentials file, in the order of their names: what `aws configure list-profiles` lists.
func Profiles(configPath, credentialsPath string) ([]string, error) {
	configured, err := readSections(configPath)
	if err != nil {
		return nil, err
	}
	credentials, err := readSections(credentialsPath)
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, one := range configured {
		switch {
		case one.header == "default":
			names = append(names, "default")
		case one.kind == "profile" && one.name != "":
			names = append(names, one.name)
		}
	}
	for _, one := range credentials {
		if one.header != "" {
			names = append(names, one.header)
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// cachedToken is a token in the cache of the AWS command line and the AWS SDKs.
type cachedToken struct {
	StartURL              string `json:"startUrl"`
	Region                string `json:"region"`
	AccessToken           string `json:"accessToken"`
	ExpiresAt             string `json:"expiresAt"`
	ClientID              string `json:"clientId"`
	ClientSecret          string `json:"clientSecret"`
	RegistrationExpiresAt string `json:"registrationExpiresAt,omitempty"`
	RefreshToken          string `json:"refreshToken,omitempty"`
}

// CachePath returns the file of the cache of the AWS command line for a portal:
// ~/.aws/sso/cache/<SHA-1 of the session name, or of the start URL>.json.
func CachePath(home string, portal Portal) string {
	key := portal.StartURL
	if portal.Session != "" {
		key = portal.Session
	}
	sum := sha1.Sum([]byte(key)) //nolint:gosec // The name of the file, not a secret.
	return filepath.Join(home, ".aws", "sso", "cache", hex.EncodeToString(sum[:])+".json")
}

// Save writes the token into the cache of the AWS command line, where the command line,
// the AWS SDKs and other tools find it for a profile of the same portal. Only the person
// can read the file. It returns the path of the file.
func (t *Token) Save(home string) (string, error) {
	t.mu.Lock()
	cached := cachedToken{StartURL: t.portal.StartURL, Region: t.portal.Region,
		AccessToken: t.access, ExpiresAt: t.expires.UTC().Format(time.RFC3339),
		ClientID: t.client.id, ClientSecret: t.client.secret, RefreshToken: t.refresh}
	if !t.client.expires.IsZero() {
		cached.RegistrationExpiresAt = t.client.expires.UTC().Format(time.RFC3339)
	}
	t.mu.Unlock()
	data, err := json.Marshal(cached)
	if err != nil {
		return "", fmt.Errorf("encode the token for the cache: %w", err)
	}
	path := CachePath(home, t.portal)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", fmt.Errorf("create the cache directory of the AWS command line: %w", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", fmt.Errorf("write the token into the cache of the AWS command line: %w", err)
	}
	return path, nil
}
