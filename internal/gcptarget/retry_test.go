package gcptarget

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/gcptest"
)

// shortWaits makes the waits between the calls of a token short for the time of the test.
func shortWaits(t *testing.T, wait time.Duration) {
	t.Helper()
	previous := retryWait
	retryWait = wait
	t.Cleanup(func() { retryWait = previous })
}

// googleAnswer is an answer of IAM Credentials with a status, whose message holds no token.
func googleAnswer(status int) gcptest.Error {
	return gcptest.Error{Status: status, Reason: http.StatusText(status),
		Message: "IAM Credentials answered " + http.StatusText(status)}
}

// issueAfter returns the number of calls that the issuer made for a token of the applier
// when IAM Credentials first answers each status of first once, and the error of the issuer.
func issueAfter(t *testing.T, first ...int) (int, error) {
	t.Helper()
	project := standIn(t)
	for _, status := range first {
		project.FailOnce(gcptest.MethodGenerateAccessToken, googleAnswer(status))
	}
	cred, err := issuer(iamCredentials(project), &coreSource{token: coreToken}, &recorder{}).
		Issue(context.Background(), applyGrant(), time.Hour)
	if err == nil && (cred.GCP == nil || cred.GCP.AccessToken != applierToken) {
		t.Fatalf("credential %v, want the token of the applier", cred.GCP)
	}
	if err != nil {
		leaks(t, "the error", fmt.Sprintf("%v %+v %#v", err, err, err))
	}
	return len(project.Calls(gcptest.MethodGenerateAccessToken)), err
}

// An answer of 429 or of 500 and more can pass, so the issuer asks again, as the AWS SDK
// asks STS again: the token comes with a later call.
func TestTheIssuerAsksAgainAfterAnAnswerThatCanPass(t *testing.T) {
	shortWaits(t, time.Millisecond)
	cases := map[string][]int{
		"503 then 200":      {http.StatusServiceUnavailable},
		"429 then 200":      {http.StatusTooManyRequests},
		"500, 502 then 200": {http.StatusInternalServerError, http.StatusBadGateway},
	}
	for name, first := range cases {
		calls, err := issueAfter(t, first...)
		if err != nil || calls != len(first)+1 {
			t.Errorf("%s: error %v after %d calls, want the token after %d", name, err, calls,
				len(first)+1)
		}
	}
}

// After three answers that can pass, the issuer stops with the last answer. The second wait
// is twice the first.
func TestTheIssuerAsksThreeTimesInAll(t *testing.T) {
	shortWaits(t, 50*time.Millisecond)
	started := time.Now()
	calls, err := issueAfter(t, http.StatusTooManyRequests, http.StatusServiceUnavailable,
		http.StatusServiceUnavailable, http.StatusServiceUnavailable)
	if err == nil || calls != 3 {
		t.Fatalf("error %v after %d calls, want an error after 3", err, calls)
	}
	if took := time.Since(started); took < 150*time.Millisecond {
		t.Errorf("the three calls took %s, want at least the waits of 50 and 100 ms", took)
	}
	for _, part := range []string{"IAM Credentials answered 503 for a token of " +
		applierAccount, "The issuer asked 3 times"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("error %q does not hold %q", err, part)
		}
	}
}

// A refusal other than 429 does not pass, so the issuer asks once.
func TestTheIssuerDoesNotAskAgainAfterARefusal(t *testing.T) {
	shortWaits(t, time.Millisecond)
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized,
		http.StatusForbidden, http.StatusNotFound} {
		calls, err := issueAfter(t, status)
		if err == nil || calls != 1 || !strings.Contains(err.Error(), fmt.Sprint(status)) {
			t.Errorf("%d: error %v after %d calls, want the refusal after one", status, err,
				calls)
		}
	}
}

// waitLog is a log handler that closes waiting when the issuer logs the start of a wait
// before a new call. The issuer logs it after it read the answer of the call before.
type waitLog struct {
	once    sync.Once
	waiting chan struct{}
}

func (w *waitLog) Enabled(context.Context, slog.Level) bool { return true }

func (w *waitLog) Handle(_ context.Context, record slog.Record) error {
	if strings.Contains(record.Message, "so the issuer asks again") {
		w.once.Do(func() { close(w.waiting) })
	}
	return nil
}

func (w *waitLog) WithAttrs([]slog.Attr) slog.Handler { return w }

func (w *waitLog) WithGroup(string) slog.Handler { return w }

// waitForTheWait waits until the issuer starts its wait before a new call. A wait for the
// call alone is not enough: the stand-in counts the call before the issuer reads the answer,
// and an end of the context in that time ends the call and not the wait.
func waitForTheWait(t *testing.T, waiting <-chan struct{}) {
	t.Helper()
	select {
	case <-waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("the issuer did not start a wait before a new call")
	}
}

// The first wait is one second, and the end of the context of the grant ends the waits.
func TestTheWaitBetweenTwoCallsEndsWithTheContext(t *testing.T) {
	if retryWait != time.Second {
		t.Errorf("the first wait is %s, want 1s", retryWait)
	}
	shortWaits(t, time.Hour)
	project := standIn(t)
	project.Fail(gcptest.MethodGenerateAccessToken, googleAnswer(http.StatusServiceUnavailable))
	logged := &waitLog{waiting: make(chan struct{})}
	previous := slog.Default()
	slog.SetDefault(slog.New(logged))
	t.Cleanup(func() { slog.SetDefault(previous) })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := issuer(iamCredentials(project), &coreSource{token: coreToken},
			&recorder{}).Issue(ctx, applyGrant(), time.Hour)
		done <- err
	}()
	waitForTheWait(t, logged.waiting)
	cancel()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "context canceled") ||
			!strings.Contains(err.Error(), "last answer") {
			t.Errorf("error %v, want the end of the context and the last answer", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the issuer kept waiting after the end of the context")
	}
	if calls := len(project.Calls(gcptest.MethodGenerateAccessToken)); calls != 1 {
		t.Errorf("%d calls, want 1", calls)
	}
}
