package gcemetadata_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/gcemetadata"
	"github.com/statik/site-reliability-clanker/internal/gcptest"
)

func reader(url string) gcemetadata.Reader {
	return gcemetadata.Reader{URL: url, Client: &http.Client{Timeout: time.Second},
		Attempts: 3, Wait: time.Millisecond}
}

func instance() *gcptest.Metadata {
	return &gcptest.Metadata{Token: "token-1", Values: map[string]string{
		"project/project-id": "fixture-project",
		"instance/zone":      "projects/123/zones/us-central1-a",
		"instance/name":      "clanker-prod-core-abcd",
		"instance/service-accounts/default/email":     "core@fixture-project.example.test",
		"instance/attributes/clanker-env":             "prod",
		"instance/attributes/another-attribute-value": "x",
	}}
}

func TestInstanceReadsTheIdentityOfTheInstance(t *testing.T) {
	m := instance()
	got, err := reader(gcptest.StartMetadata(t, m)).Instance(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := gcemetadata.Instance{Project: "fixture-project", Zone: "us-central1-a",
		Name: "clanker-prod-core-abcd", ServiceAccount: "core@fixture-project.example.test"}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestInstanceWithoutAServiceAccountHasNoEmail(t *testing.T) {
	m := instance()
	m.Token = ""
	got, err := reader(gcptest.StartMetadata(t, m)).Instance(t.Context())
	if err != nil || got.ServiceAccount != "" || got.Project == "" {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestTokenReadsTheAccessTokenWithItsLifetime(t *testing.T) {
	m := instance()
	m.ExpiresIn = 600
	got, err := reader(gcptest.StartMetadata(t, m)).Token(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	left := time.Until(got.Expiry)
	if got.AccessToken != "token-1" || got.TokenType != "Bearer" || left < 590*time.Second ||
		left > 600*time.Second {
		t.Errorf("token %+v, %s left", got, left)
	}
}

func TestTokenSourceReusesATokenUntilItEnds(t *testing.T) {
	m := instance()
	source := reader(gcptest.StartMetadata(t, m)).TokenSource(t.Context())
	for range 3 {
		if _, err := source.Token(); err != nil {
			t.Fatal(err)
		}
	}
	reads := 0
	for _, call := range m.Calls() {
		if strings.HasSuffix(call, "/token") {
			reads++
		}
	}
	if reads != 1 {
		t.Errorf("%d token reads, want 1", reads)
	}
}

func TestTokenFailsWithAReasonForEachKindOfAnswer(t *testing.T) {
	cases := map[string]struct {
		change func(*gcptest.Metadata)
		want   string
	}{
		"no service account": {func(m *gcptest.Metadata) { m.Token = "" },
			"the instance has no service account"},
		"refused": {func(m *gcptest.Metadata) { m.TokenStatus = http.StatusForbidden },
			"answered 403 Forbidden"},
	}
	for name, c := range cases {
		m := instance()
		c.change(m)
		_, err := reader(gcptest.StartMetadata(t, m)).Token(t.Context())
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestGetTriesAgainAfterAServerError(t *testing.T) {
	m := instance()
	m.Flaky = 2
	got, err := reader(gcptest.StartMetadata(t, m)).Get(t.Context(), "project/project-id")
	if err != nil || got != "fixture-project" {
		t.Fatalf("got %q, %v", got, err)
	}
	m = instance()
	m.Flaky = 3
	_, err = reader(gcptest.StartMetadata(t, m)).Get(t.Context(), "project/project-id")
	if err == nil || !strings.Contains(err.Error(), "503") || len(m.Calls()) != 3 {
		t.Errorf("after 3 attempts: got %v", err)
	}
}

func TestGetDoesNotTryAgainAfterARefusal(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Metadata-Flavor", "Google")
		http.Error(w, "no", http.StatusForbidden)
	}))
	t.Cleanup(server.Close)
	if _, err := reader(server.URL+"/").Get(t.Context(), "x"); err == nil || calls != 1 {
		t.Errorf("%d calls, error %v", calls, err)
	}
}

func TestGetReportsAnAttributeThatIsNotSet(t *testing.T) {
	_, err := reader(gcptest.StartMetadata(t, instance())).Get(t.Context(),
		"instance/attributes/missing")
	if !errors.Is(err, gcemetadata.ErrNotFound) {
		t.Errorf("got %v", err)
	}
}

func TestGetRefusesAServerThatIsNotTheMetadataServer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("a web page"))
	}))
	t.Cleanup(server.Close)
	_, err := reader(server.URL+"/").Get(t.Context(), "project/project-id")
	if err == nil || !strings.Contains(err.Error(), "without the header Metadata-Flavor: "+
		"Google") {
		t.Errorf("got %v", err)
	}
}

func TestGetStopsWhenTheContextEnds(t *testing.T) {
	m := instance()
	m.Flaky = 100
	r := reader(gcptest.StartMetadata(t, m))
	r.Wait = time.Hour
	r.Attempts = 5
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := r.Get(ctx, "project/project-id")
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the read did not stop")
	}
}

// idToken stands for an ID token that the metadata server signs: three parts with dots.
const idToken = "eyJhbGciOiJSUzI1NiJ9.eyJhdWQiOiJjb3JlIn0.c2lnbmF0dXJl"

// The reader asks for the ID token of the default account with the audience exactly as
// given, in the full format.
func TestIdentityAsksForTheAudienceAsItIsInTheFullFormat(t *testing.T) {
	for _, audience := range []string{"https://core.example.test",
		"https://core.example.test/"} {
		var asked []string
		m := instance()
		m.IDToken = func(audience string) string {
			asked = append(asked, audience)
			return idToken
		}
		got, err := reader(gcptest.StartMetadata(t, m)).Identity(t.Context(), audience)
		if err != nil || got != idToken {
			t.Fatalf("%s: got %q, %v", audience, got, err)
		}
		want := "instance/service-accounts/default/identity?audience=" +
			url.QueryEscape(audience) + "&format=full"
		if calls := m.Calls(); len(calls) != 1 || calls[0] != want {
			t.Errorf("%s: calls %q, want %q", audience, calls, want)
		}
		if len(asked) != 1 || asked[0] != audience {
			t.Errorf("the server got the audience %q, want exactly %q", asked, audience)
		}
	}
}

func TestIdentitySendsTheHeaderOfTheMetadataServer(t *testing.T) {
	var flavor, path string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flavor, path = r.Header.Get("Metadata-Flavor"), r.URL.Path
		w.Header().Set("Metadata-Flavor", "Google")
		_, _ = w.Write([]byte(idToken))
	}))
	t.Cleanup(server.Close)
	if _, err := reader(server.URL+"/computeMetadata/v1/").Identity(t.Context(),
		"https://core.example.test"); err != nil {
		t.Fatal(err)
	}
	if flavor != "Google" || path != "/computeMetadata/v1/instance/service-accounts/default/"+
		"identity" {
		t.Errorf("Metadata-Flavor %q, path %q", flavor, path)
	}
}

// Each failure gives a reason, and no error holds what the server answered.
func TestIdentityFailsWithAReasonAndWithoutTheAnswer(t *testing.T) {
	const notAJWT = "eyJhbGciOiJSUzI1NiJ9.secret-part-of-the-answer"
	cases := map[string]struct {
		audience string
		change   func(*gcptest.Metadata)
		want     string
	}{
		"no service account": {"https://core.example.test", func(*gcptest.Metadata) {},
			"the instance has no service account, so the metadata server gives no ID token"},
		"no audience": {"", func(m *gcptest.Metadata) {
			m.IDToken = func(string) string { return idToken }
		}, "an ID token needs an audience"},
		"not a JWT": {"https://core.example.test", func(m *gcptest.Metadata) {
			m.IDToken = func(string) string { return notAJWT }
		}, "that is not a JSON Web Token of three parts"},
		"an empty part": {"https://core.example.test", func(m *gcptest.Metadata) {
			m.IDToken = func(string) string { return "header..signature" }
		}, "that is not a JSON Web Token of three parts"},
		"server error": {"https://core.example.test", func(m *gcptest.Metadata) {
			m.IDToken = func(string) string { return idToken }
			m.Flaky = 3
		}, "answered 503"},
	}
	for name, c := range cases {
		m := instance()
		c.change(m)
		got, err := reader(gcptest.StartMetadata(t, m)).Identity(t.Context(), c.audience)
		if err == nil || got != "" || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %q, %v; want %q", name, got, err, c.want)
			continue
		}
		for _, secret := range []string{idToken, notAJWT, "secret-part", "header..signature"} {
			if strings.Contains(fmt.Sprintf("%v %+v %#v", err, err, err), secret) {
				t.Errorf("%s: the error holds %q: %v", name, secret, err)
			}
		}
	}
}

// A refusal of the metadata server names its status, not a server that is not the metadata
// server.
func TestARefusalOfTheMetadataServerNamesItsStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Metadata-Flavor", "Google")
		http.Error(w, "non-empty audience parameter required", http.StatusBadRequest)
	}))
	t.Cleanup(server.Close)
	_, err := reader(server.URL+"/").Identity(t.Context(), "https://core.example.test")
	if err == nil || !strings.Contains(err.Error(), "the metadata server answered 400 Bad "+
		"Request") || strings.Contains(err.Error(), "not the metadata server") {
		t.Errorf("got %v", err)
	}
}
