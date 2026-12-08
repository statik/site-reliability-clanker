package scrub_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/scrub"
)

// vector is one case of testdata/vectors.json. evals/tests/test_scrub_vectors.py runs the
// same file against the Python mirror of the scrubber.
type vector struct {
	Name   string   `json:"name"`
	Known  []string `json:"known"`
	Values []string `json:"values"`
	In     string   `json:"in"`
	Want   string   `json:"want"`
	Secret string   `json:"secret"`
	Limit  int      `json:"limit"`
}

func readVectors(t *testing.T) map[string][]vector {
	t.Helper()
	raw, err := os.ReadFile("testdata/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Text   []vector `json:"text"`
		Values []vector `json:"values"`
		JSON   []vector `json:"json"`
		Cut    []vector `json:"cut"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("testdata/vectors.json: %v", err)
	}
	return map[string][]vector{"text": file.Text, "values": file.Values, "json": file.JSON,
		"cut": file.Cut}
}

// withKnown registers the known values of a case for one call and removes them after it.
func withKnown(known []string, call func() string) string {
	defer scrub.Forget()
	scrub.Add(known...)
	return call()
}

func TestTextGivesTheOutputOfEachVector(t *testing.T) {
	t.Cleanup(scrub.Forget)
	for _, v := range readVectors(t)["text"] {
		got := withKnown(v.Known, func() string { return scrub.Text(v.In) })
		if got != v.Want {
			t.Errorf("%s: got %q, want %q", v.Name, got, v.Want)
		}
		if v.Secret != "" && strings.Contains(got, v.Secret) {
			t.Errorf("%s: the secret is still in the output: %s", v.Name, got)
		}
		if json.Valid([]byte(v.In)) && !json.Valid([]byte(got)) {
			t.Errorf("%s: the input is JSON and the output is not: %s", v.Name, got)
		}
	}
}

func TestReplaceValuesGivesTheOutputOfEachVector(t *testing.T) {
	for _, v := range readVectors(t)["values"] {
		if got := scrub.ReplaceValues(v.In, v.Values, "X"); got != v.Want {
			t.Errorf("%s: got %q, want %q", v.Name, got, v.Want)
		}
	}
}

func TestJSONGivesTheOutputOfEachVector(t *testing.T) {
	t.Cleanup(scrub.Forget)
	for _, v := range readVectors(t)["json"] {
		got := withKnown(v.Known, func() string {
			out, err := scrub.JSON([]byte(v.In))
			if err != nil {
				t.Errorf("%s: %v", v.Name, err)
			}
			return string(out)
		})
		if got != v.Want {
			t.Errorf("%s: got %s, want %s", v.Name, got, v.Want)
		}
		if !json.Valid([]byte(got)) {
			t.Errorf("%s: the output is not JSON: %s", v.Name, got)
		}
	}
}

func TestCutGivesTheOutputOfEachVector(t *testing.T) {
	t.Cleanup(scrub.Forget)
	for _, v := range readVectors(t)["cut"] {
		got := withKnown(v.Known, func() string { return scrub.Cut(v.In, v.Limit) })
		if got != v.Want {
			t.Errorf("%s: got %q, want %q", v.Name, got, v.Want)
		}
	}
}

// A second pass of the scrubber over its own output changes nothing. The Author tool
// read_file scrubs a file before it cuts it, and Agent.complete scrubs the result again.
func TestASecondPassOfTextChangesNothing(t *testing.T) {
	t.Cleanup(scrub.Forget)
	for _, v := range readVectors(t)["text"] {
		got := withKnown(v.Known, func() string { return scrub.Text(v.Want) })
		if got != v.Want {
			t.Errorf("%s: the second pass changed %q to %q", v.Name, v.Want, got)
		}
	}
}

func TestJSONRefusesATextThatIsNotOneJSONValue(t *testing.T) {
	for _, in := range []string{"", "{", `{"a":}`, `{} {}`, `"a" "b"`, `{"a":"b"`, "]", "NaN"} {
		if out, err := scrub.JSON([]byte(in)); err == nil {
			t.Errorf("scrub.JSON(%q) = %s, want an error", in, out)
		}
	}
}
