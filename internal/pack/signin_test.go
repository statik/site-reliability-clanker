package pack_test

import (
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
)

// signIn returns a generated input of the test pack with a sign-in that has these fields
// in place of those of a valid sign-in on the route /api.
func signIn(change map[string]any) func(map[string]any) {
	fields := map[string]any{"user": "admin@example.com", "path": "/api/v2/users/login",
		"body": "json", "user_field": "email", "password_field": "password", "status": 201}
	maps.Copy(fields, change)
	for name, value := range change {
		if value == nil {
			delete(fields, name)
		}
	}
	return in("deploy", "inputs", []any{map[string]any{"key": "admin-password",
		"title": "Admin password", "kind": "generated", "sign_in": fields}})
}

func TestASignInLoadsWithAPathOnTheRoute(t *testing.T) {
	cases := map[string]func(map[string]any){
		"a JSON body":               signIn(nil),
		"a path that is the prefix": signIn(map[string]any{"path": "/api"}),
		"a form with fixed fields": signIn(map[string]any{"body": "form",
			"path": "/v2/token", "user_field": "username", "user": "admin",
			"fields": map[string]any{"grant_type": "password", "client_id": "admin-cli"}}),
		"status 200":                   signIn(map[string]any{"status": 200}),
		"status 299":                   signIn(map[string]any{"status": 299}),
		"a user name of 64 characters": signIn(map[string]any{"user": strings.Repeat("a", 64)}),
		"four fixed fields": signIn(map[string]any{"fields": map[string]any{"a": "1", "b": "2",
			"c": "3", "d": "4"}}),
		"any path on a route with no paths": func(m map[string]any) {
			signIn(map[string]any{"path": "/login"})(m)
			delete(m["deploy"].(map[string]any)["route"].(map[string]any), "paths")
		},
	}
	for name, change := range cases {
		if _, err := pack.Load(packFiles(manifest(t, change)), "p"); err != nil {
			t.Errorf("%s: the pack does not load: %v", name, err)
		}
	}
}

func TestLoadRefusesASignInThatIsNotSafe(t *testing.T) {
	cases := map[string]struct {
		change func(map[string]any)
		want   string
	}{
		"a sign-in of an input that a person gives": {in("deploy", "inputs", []any{
			map[string]any{"key": "license", "title": "Licence", "kind": "text",
				"sign_in": map[string]any{"user": "admin"}}}),
			"the input license has sign_in"},
		"no user": {signIn(map[string]any{"user": nil}), `the sign_in.user ""`},
		"a user with a space": {signIn(map[string]any{"user": "the admin"}),
			`the sign_in.user "the admin"`},
		"a user of 65 characters": {signIn(map[string]any{"user": strings.Repeat("a", 65)}),
			"the sign_in.user"},
		"no path": {signIn(map[string]any{"path": nil}), `the sign_in.path ""`},
		"a path off the route": {signIn(map[string]any{"path": "/login"}),
			`the sign_in.path "/login"`},
		"a path that only starts like a prefix": {signIn(map[string]any{
			"path": "/apix/login"}), `the sign_in.path "/apix/login"`},
		"a path with a step up": {signIn(map[string]any{"path": "/api/../login"}),
			`the sign_in.path "/api/../login"`},
		"a path with a query": {signIn(map[string]any{"path": "/api/login?next=x"}),
			`the sign_in.path "/api/login?next=x"`},
		"an address in place of a path": {signIn(map[string]any{
			"path": "http://other.example/api"}), "the sign_in.path"},
		"a body that is not read": {signIn(map[string]any{"body": "xml"}),
			`the sign_in.body of the input admin-password is "xml"`},
		"status 302": {signIn(map[string]any{"status": 302}),
			"the sign_in.status of the input admin-password is 302"},
		"status 199": {signIn(map[string]any{"status": 199}), "is 199"},
		"no status":  {signIn(map[string]any{"status": nil}), "is 0"},
		"no password field": {signIn(map[string]any{"password_field": nil}),
			`the field ""`},
		"the user and the password in one field": {signIn(map[string]any{
			"password_field": "email"}), `the field "email"`},
		"a fixed field that is the password field": {signIn(map[string]any{
			"fields": map[string]any{"password": "x"}}), `the field "password"`},
		"a field name that is not a name": {signIn(map[string]any{
			"fields": map[string]any{"Grant-Type": "password"}}), `the field "Grant-Type"`},
		"a fixed value with a space": {signIn(map[string]any{
			"fields": map[string]any{"scope": "openid email"}}), "the field scope"},
		"five fixed fields": {signIn(map[string]any{"fields": map[string]any{"a": "1",
			"b": "2", "c": "3", "d": "4", "e": "5"}}), "at most 4 fields"},
		"a field that does not exist": {signIn(map[string]any{"method": "GET"}),
			"unknown field"},
	}
	for name, tc := range cases {
		_, err := pack.Load(packFiles(manifest(t, tc.change)), "p")
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want one with %q", name, err, tc.want)
		}
	}
}

// The request of a sign-in has the fixed fields, the user and the value, and nothing else.
func TestTheRequestOfASignInHasTheUserAndTheValue(t *testing.T) {
	s := pack.SignIn{User: "admin", UserField: "username", PasswordField: "password",
		Fields: map[string]string{"grant_type": "password", "client_id": "admin-cli"}}
	want := map[string]string{"username": "admin", "password": "the value",
		"grant_type": "password", "client_id": "admin-cli"}
	if got := s.Request("the value"); !maps.Equal(got, want) {
		t.Errorf("Request() = %v, want %v", got, want)
	}
}

// load returns the manifest of a pack of this repository.
func load(t *testing.T, dir string) pack.Pack {
	t.Helper()
	app, err := pack.Load(os.DirFS(packtest.Root(t)), dir)
	if err != nil {
		t.Fatal(err)
	}
	return app
}

// The admin passwords of Coder and Keycloak are generated inputs that the core checks with
// a sign-in before the dashboard shows them (#387), and each pack keeps the random first
// password that the application stores at its first start.
func TestTheAdminPasswordsOfCoderAndKeycloakAreCheckedBeforeTheyShow(t *testing.T) {
	cases := map[string]struct {
		dir, secret, user, path string
	}{
		"coder": {"packs/coder", "first-user-password", "admin@example.com",
			"/api/v2/users/login"},
		"keycloak": {"packs/keycloak", "admin-password", "admin",
			"/realms/master/protocol/openid-connect/token"},
	}
	for name, c := range cases {
		app := load(t, c.dir)
		inputs := app.Deploy.Inputs
		if len(inputs) != 1 || inputs[0].Key != "admin-password" ||
			inputs[0].Kind != pack.InputGenerated || inputs[0].SignIn == nil {
			t.Fatalf("%s: inputs %+v, want the generated admin-password with a sign-in", name,
				inputs)
		}
		if s := inputs[0].SignIn; s.User != c.user || s.Path != c.path {
			t.Errorf("%s: the sign-in is %+v", name, *s)
		}
		if len(app.Deploy.Secrets) != 1 || app.Deploy.Secrets[0] != c.secret {
			t.Errorf("%s: secrets %v, want the first password %s", name, app.Deploy.Secrets,
				c.secret)
		}
		if app.Deploy.Extras != "extras" {
			t.Errorf("%s: no extras chart, which runs the Job of the password", name)
		}
	}
}

// The Job that sets the password and the chart that makes the user name the user of the
// sign-in: with another name the core would check a user that the Job never set.
func TestTheJobsSetThePasswordOfTheUserOfTheSignIn(t *testing.T) {
	root := packtest.Root(t)
	cases := map[string]struct {
		dir  string
		want map[string]string
	}{
		"coder": {"packs/coder", map[string]string{
			"extras/templates/first-user.yaml": "- name: FIRST_USER_EMAIL\n" +
				"              value: admin@example.com\n"}},
		"keycloak": {"packs/keycloak", map[string]string{
			"extras/templates/admin-password.yaml": "- name: ADMIN_USER\n" +
				"              value: admin\n",
			"chart/values.yaml": "admin:\n  username: admin\n"}},
	}
	for name, c := range cases {
		user := load(t, c.dir).Deploy.Inputs[0].SignIn.User
		for file, text := range c.want {
			content, err := os.ReadFile(root + "/" + c.dir + "/" + file)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(strings.TrimSpace(text), user) ||
				!strings.Contains(string(content), text) {
				t.Errorf("%s: %s does not have the user %s of the sign-in", name, file, user)
			}
		}
	}
}
