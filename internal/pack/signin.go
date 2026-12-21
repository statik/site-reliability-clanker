package pack

import (
	"fmt"
	"regexp"
	"strings"
)

// Bodies of a sign-in request.
const (
	// SignInJSON sends the fields as a JSON object of strings.
	SignInJSON = "json"
	// SignInForm sends the fields as a URL-encoded form.
	SignInForm = "form"
)

// maxSignInFields is the most fixed fields that a sign-in request can have.
const maxSignInFields = 4

var (
	// A user is a user name or an email address.
	signInUserPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@+-]{0,63}$`)
	// A fixed field value is one word, such as the name of a client of OpenID Connect.
	signInValuePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
)

// SignIn says how the core checks that the value of a generated input signs in to the
// application, before the dashboard shows it (docs/PACKS.md D.1). The core sends one POST
// to Path on the address of the pack, with the fixed Fields, the field UserField set to
// User and the field PasswordField set to the value.
type SignIn struct {
	// User is the user that signs in with the value. The dashboard shows it with the value.
	User string `json:"user"`
	// Path is the path of the request on the address of the pack.
	Path string `json:"path"`
	// Body is SignInJSON or SignInForm.
	Body string `json:"body"`
	// UserField and PasswordField are the fields of the request that hold the user and the
	// value.
	UserField     string `json:"user_field"`
	PasswordField string `json:"password_field"`
	// Fields are the other fields of the request, with fixed values, such as the client of
	// OpenID Connect.
	Fields map[string]string `json:"fields,omitempty"`
	// Status is the status of an answer that lets the user in, from 200 to 299.
	Status int `json:"status"`
}

// Request returns the fields of the request that signs in with the value.
func (s SignIn) Request(value string) map[string]string {
	fields := map[string]string{s.UserField: s.User, s.PasswordField: value}
	for name, fixed := range s.Fields {
		fields[name] = fixed
	}
	return fields
}

// checkSignIns checks the sign-in of each input. Only a generated input can have one, and
// its path must be on the route of the pack.
func (p Pack) checkSignIns() error {
	for _, input := range p.Deploy.Inputs {
		if input.SignIn == nil {
			continue
		}
		if input.Kind != InputGenerated {
			return fmt.Errorf("the input %s has sign_in, which only an input of the kind %q "+
				"has: the core checks the value that it makes", input.Key, InputGenerated)
		}
		if err := checkSignIn(input.Key, *input.SignIn, p.Deploy.Route); err != nil {
			return err
		}
	}
	return nil
}

// checkSignIn checks the sign-in of the input key against the route of the pack.
func checkSignIn(key string, s SignIn, route *Route) error {
	if !signInUserPattern.MatchString(s.User) {
		return fmt.Errorf("the sign_in.user %q of the input %s must match %s", s.User, key,
			signInUserPattern)
	}
	if !urlPathPattern.MatchString(s.Path) || hasDotStep(s.Path) || !onRoute(s.Path, route) {
		return fmt.Errorf("the sign_in.path %q of the input %s must match %s, have no \".\" "+
			"or \"..\" step, and be below a prefix of deploy.route.paths", s.Path, key,
			urlPathPattern)
	}
	if s.Body != SignInJSON && s.Body != SignInForm {
		return fmt.Errorf("the sign_in.body of the input %s is %q; this version reads %q or %q",
			key, s.Body, SignInJSON, SignInForm)
	}
	if s.Status < 200 || s.Status > 299 {
		return fmt.Errorf("the sign_in.status of the input %s is %d; it must be from 200 to "+
			"299, the answer that lets the user in", key, s.Status)
	}
	return checkSignInFields(key, s)
}

// checkSignInFields checks the names and the fixed values of the fields of a sign-in.
func checkSignInFields(key string, s SignIn) error {
	names := []string{s.UserField, s.PasswordField}
	if len(s.Fields) > maxSignInFields {
		return fmt.Errorf("the sign_in.fields of the input %s must have at most %d fields", key,
			maxSignInFields)
	}
	for name, value := range s.Fields {
		if !signInValuePattern.MatchString(value) {
			return fmt.Errorf("the value of the field %s of the sign_in of the input %s must "+
				"match %s", name, key, signInValuePattern)
		}
		names = append(names, name)
	}
	seen := map[string]bool{}
	for _, name := range names {
		if !variablePattern.MatchString(name) || seen[name] {
			return fmt.Errorf("the field %q of the sign_in of the input %s must match %s and "+
				"be one field one time: user_field, password_field and the fields", name, key,
				variablePattern)
		}
		seen[name] = true
	}
	return nil
}

// onRoute reports whether the route of the pack sends a request on path to the application:
// a route with no paths has every path, and a prefix covers itself and each path below it.
func onRoute(path string, route *Route) bool {
	if route == nil || len(route.Paths) == 0 {
		return true
	}
	for _, prefix := range route.Paths {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}
