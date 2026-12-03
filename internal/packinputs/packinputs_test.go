package packinputs_test

import (
	"encoding/base64"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
	"github.com/statik/site-reliability-clanker/internal/packinputs"
	"github.com/statik/site-reliability-clanker/internal/scrub"
)

const (
	keySetting  = "CLANKER_PACK_HARBOR_LICENSE_KEY"
	fileSetting = "CLANKER_PACK_HARBOR_LICENSE_FILE"
)

// licensed returns the second test pack with a licence that is a key or a file, and the
// password of a first administrator that the core makes.
func licensed(t *testing.T) pack.Pack {
	t.Helper()
	app := packtest.Second(t)
	app.Deploy.Inputs = []pack.Input{
		{Key: "license-key", Title: "Licence key", Kind: pack.InputText, Group: "license"},
		{Key: "license-file", Title: "Licence file", Kind: pack.InputFile, Group: "license"},
		{Key: "admin-password", Title: "Admin password", Kind: pack.InputGenerated},
	}
	return app
}

func settings(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func TestALicenceKeyIsEnoughForTheGroup(t *testing.T) {
	values, err := packinputs.Given(licensed(t), settings(map[string]string{
		keySetting: "  key-value-of-a-test  "}))
	if err != nil || len(values) != 1 || values["license-key"] != "key-value-of-a-test" {
		t.Errorf("Given() = %v, %v", values, err)
	}
}

// A pack whose only input is generated needs no setting: nothing is missing.
func TestAGeneratedInputIsNeverMissing(t *testing.T) {
	app := packtest.Second(t)
	app.Deploy.Inputs = []pack.Input{
		{Key: "admin-password", Title: "Admin password", Kind: pack.InputGenerated}}
	given, err := packinputs.Given(app, settings(nil))
	if err != nil || len(given) != 0 {
		t.Errorf("Given() = %v, %v", given, err)
	}
	values, err := packinputs.Values(app, []byte("signing-key"), settings(nil))
	if err != nil || len(values) != 1 || len(values["admin-password"]) != 32 {
		t.Errorf("Values() = %d values, %v", len(values), err)
	}
}

func TestAPackWithoutItsLicenceSaysWhereTheSettingGoes(t *testing.T) {
	_, err := packinputs.Values(licensed(t), []byte("signing-key"), settings(nil))
	if err == nil {
		t.Fatal("no error for a pack without its licence")
	}
	for _, want := range []string{"the pack harbor", "does not install without its inputs",
		keySetting + " (Licence key) or " + fileSetting + " (Licence file, the file in base64)",
		"secrets.env", "not encrypted", "mode 0600", "SecureString"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not have %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "ADMIN_PASSWORD") {
		t.Errorf("the error asks for the generated input: %q", err)
	}
}

func TestAnInputThatIsNotValidStopsTheStartWithoutItsValue(t *testing.T) {
	cases := map[string]struct {
		setting, value, want string
	}{
		"a file that is not base64": {fileSetting, "not*base64*value", "it is not base64"},
		"a file that is not text": {fileSetting,
			base64.StdEncoding.EncodeToString([]byte{0xff, 0xfe, 0x00}), "not text in UTF-8"},
		"a file over the limit": {fileSetting,
			base64.StdEncoding.EncodeToString(make([]byte, packinputs.MaxFileInput+1)),
			"the limit is"},
		"a key of two lines": {keySetting, "first-line\nsecond-line", "must be one line"},
		"a key over the limit": {keySetting, strings.Repeat("k", packinputs.MaxTextInput+1),
			"must be one line"},
	}
	for name, tc := range cases {
		_, err := packinputs.Given(licensed(t), settings(map[string]string{tc.setting: tc.value}))
		if err == nil || !strings.Contains(err.Error(), tc.want) ||
			!strings.Contains(err.Error(), tc.setting) {
			t.Errorf("%s: error %v, want one with %q and the setting", name, err, tc.want)
			continue
		}
		if strings.Contains(err.Error(), tc.value[:min(8, len(tc.value))]) {
			t.Errorf("%s: the error %q holds the value", name, err)
		}
	}
}

// The core stores no generated value: it makes the same one again from the signing key.
// Another key, pack or input gives another value, and the scrubber hides it.
func TestAGeneratedValueComesBackFromTheSigningKeyAlone(t *testing.T) {
	generate := func(key, name, input string) string {
		t.Helper()
		value, err := packinputs.Generated([]byte(key), name, input)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	first := generate("signing-key", "connect", "admin-password")
	if again := generate("signing-key", "connect", "admin-password"); again != first {
		t.Errorf("the same key gave %q and %q", first, again)
	}
	for _, other := range []string{generate("other-key", "connect", "admin-password"),
		generate("signing-key", "coder", "admin-password"),
		generate("signing-key", "connect", "other-password")} {
		if other == first {
			t.Errorf("another key, pack or input gave the same value %q", first)
		}
	}
	if len(first) != 32 || strings.ContainsAny(first, "+/=") {
		t.Errorf("the value %q is not 32 characters of base64 for URLs", first)
	}
	if got := scrub.Text("password: " + first); strings.Contains(got, first) {
		t.Errorf("the scrubber left %q", got)
	}
}

func TestNoGeneratedValueWithoutASigningKey(t *testing.T) {
	if _, err := packinputs.Generated(nil, "connect", "admin-password"); err == nil ||
		!strings.Contains(err.Error(), "signing key") {
		t.Errorf("Generated(nil) = %v", err)
	}
	if _, err := packinputs.Values(licensed(t), nil, settings(map[string]string{
		keySetting: "key-value-of-a-test"})); err == nil {
		t.Error("Values made a generated value without a signing key")
	}
}

func TestTheRevisionChangesOnlyWithAValueOrTheKey(t *testing.T) {
	first := packinputs.Revision([]byte("k"), map[string]string{"license-key": "one"})
	if again := packinputs.Revision([]byte("k"), map[string]string{"license-key": "one"}); again != first {
		t.Errorf("the same value gave %d and %d", first, again)
	}
	if other := packinputs.Revision([]byte("k"), map[string]string{"license-key": "two"}); other == first {
		t.Errorf("a new value kept the revision %d", first)
	}
	if other := packinputs.Revision([]byte("j"), map[string]string{"license-key": "one"}); other == first {
		t.Errorf("another key gave the same revision %d", first)
	}
}

// The derivation is part of every running install: a core of a later release must make the
// same value from the same signing key, or the password that the dashboard shows is not the
// one that the application reads. The value below is HKDF-SHA256 of the test key with the
// info "clanker pack input jupyterhub/shared-password", computed outside Go.
func TestTheDerivationOfAGeneratedValueStaysTheSame(t *testing.T) {
	value, err := packinputs.Generated([]byte("signing-key"), "jupyterhub", "shared-password")
	if want := "yRYK3OTiUCcscPtisOK4WyiP_IiPFVTi"; err != nil || value != want {
		t.Errorf("Generated() = %q, %v, want the known value", value, err)
	}
}

// jupyterHub returns the manifest of the JupyterHub pack of this repository.
func jupyterHub(t *testing.T) pack.Pack {
	t.Helper()
	app, err := pack.Load(os.DirFS(packtest.Root(t)), "packs/jupyterhub")
	if err != nil {
		t.Fatal(err)
	}
	return app
}

// The shared password of JupyterHub is a generated input and no random value of 50-app: the
// core makes it with no setting, so the pack never stops a start.
func TestTheSharedPasswordOfJupyterHubIsGenerated(t *testing.T) {
	app := jupyterHub(t)
	if len(app.Deploy.Secrets) != 0 {
		t.Errorf("the pack still has the random secrets %v of 50-app", app.Deploy.Secrets)
	}
	if given, err := packinputs.Given(app, settings(nil)); err != nil || len(given) != 0 {
		t.Errorf("Given() = %d values, %v", len(given), err)
	}
	key := []byte("signing-key")
	values, err := packinputs.Values(app, key, settings(nil))
	if err != nil {
		t.Fatal(err)
	}
	want, err := packinputs.Generated(key, "jupyterhub", "shared-password")
	if err != nil || len(values) != 1 || values["shared-password"] != want {
		t.Errorf("Values() has the keys %v, want only the derived shared-password", keys(values))
	}
}

// The same key gives the same revision of the inputs of JupyterHub at each start, so a
// restart of the core opens no work item of new inputs.
func TestTheSharedPasswordOfJupyterHubKeepsItsRevision(t *testing.T) {
	app, key := jupyterHub(t), []byte("signing-key")
	first, err := packinputs.Values(app, key, settings(nil))
	if err != nil {
		t.Fatal(err)
	}
	again, err := packinputs.Values(app, key, settings(nil))
	if err != nil || packinputs.Revision(key, again) != packinputs.Revision(key, first) {
		t.Error("a second start gave another revision of the same inputs")
	}
}

// keys returns the keys of the values, so that a failure prints no value.
func keys(values map[string]string) []string {
	return slices.Sorted(maps.Keys(values))
}
