package notify

import (
	"fmt"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/audit"
)

func TestDestroysTextNamesEachResourceUpToTheLimit(t *testing.T) {
	cases := map[string]struct {
		value any
		want  string
	}{
		"no field":   {nil, ""},
		"empty list": {[]string{}, ""},
		"from the orchestrator": {[]string{"destroy a.b in 30-data", "replace c.d in 50-app"},
			"2: destroy a.b in 30-data; replace c.d in 50-app"},
		"from the audit log": {[]any{"destroy a.b in 30-data"}, "1: destroy a.b in 30-data"},
		"not a list":         {"destroy a.b in 30-data", ""},
	}
	for name, c := range cases {
		if got := destroysText(c.value); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestDestroysTextOfATeardownCountsAllAndNamesTheFirst(t *testing.T) {
	lines := []string{}
	for i := range maxDestroysShown + 3 {
		lines = append(lines, fmt.Sprintf("destroy a.r%d in 30-data", i))
	}
	got := destroysText(lines)
	if !strings.HasPrefix(got, fmt.Sprintf("%d: destroy a.r0 in 30-data;", len(lines))) ||
		!strings.HasSuffix(got, "30-data (3 more on the page of the work item)") ||
		strings.Contains(got, fmt.Sprintf("a.r%d ", maxDestroysShown)) {
		t.Errorf("the text of %d destroys: %q", len(lines), got)
	}
}

// The addresses of the objects of a pack are long. The text stays inside the limit of a
// field of each chat and keeps the exact number.
func TestDestroysTextOfLongAddressesStaysInsideTheLimit(t *testing.T) {
	lines := []string{}
	for i := range 40 {
		lines = append(lines, fmt.Sprintf("destroy module.platform.module.pack[\"analytics\"]."+
			"kubernetes_role_binding_v1.debugger[\"analytics-%02d\"] in 40-platform", i))
	}
	got := destroysText(lines)
	if len(got) > maxDestroysText+60 || !strings.HasPrefix(got, "40: destroy ") ||
		!strings.Contains(got, " more on the page of the work item)") {
		t.Errorf("the text of 40 long destroys has %d characters: %q", len(got), got)
	}
	long := []string{"destroy " + strings.Repeat("x", maxDestroysText) + " in 30-data"}
	if got := destroysText(long); got != "1: the page of the work item lists them" {
		t.Errorf("the text of one address longer than the limit: %q", got)
	}
}

func auditEvent(data map[string]any) audit.Event {
	return audit.Event{Type: "approval.requested", Actor: "orchestrator", WorkItem: "WI-0001",
		Summary: "Approval needed: Remove the old cache", Data: data}
}

func TestTheMessageOfARequestForApprovalNamesTheDestroysFirst(t *testing.T) {
	n := &Notifier{baseURL: "http://127.0.0.1:7070"}
	m := n.message(auditEvent(map[string]any{"tier": "T2",
		"destroys": []string{"destroy a.b in 30-data"}}), Route{Urgency: "immediate"})
	if len(m.Facts) == 0 || m.Facts[0] != [2]string{"Destroys or replaces",
		"1: destroy a.b in 30-data"} {
		t.Errorf("facts %q, want the destroys first", m.Facts)
	}
	m = n.message(auditEvent(map[string]any{"tier": "T2"}), Route{Urgency: "immediate"})
	for _, fact := range m.Facts {
		if fact[0] == "Destroys or replaces" {
			t.Errorf("a request whose plans destroy nothing has the fact %q", fact)
		}
	}
}
