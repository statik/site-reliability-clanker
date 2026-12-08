package agent

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/scrub"
)

func TestScrubAnswerKeepsAJSONAnswerValid(t *testing.T) {
	scrub.Add("known-answer-value-77")
	quote := `\"`
	answers := map[string]string{
		"sentence":       `{"tier":"T2","concerns":["the new password is hunter2 in the diff"]}`,
		"escaped quote":  `{"sentence":"the log has password=hunter2` + quote + ` and more","n":1}`,
		"number":         `{"sentence":"ok","token_count": 12345}`,
		"nested object":  `{"secret": {"name": "x"}, "sentence": "password is abc123"}`,
		"known value":    `{"evidence":"| relay | known-answer-value-77 |"}`,
		"named field":    `{"password":"hunter2","token_count": 5}`,
		"code fence":     "Here it is:\n```json\n" + `{"sentence":"token is ab12cd"}` + "\n```",
		"tool arguments": `{"title":"Rotate","body":"redis-cli -a hunter2 ping"}`,
	}
	for name, answer := range answers {
		if _, err := firstObject(answer); err != nil {
			t.Fatalf("%s: the test answer has no object: %v", name, err)
		}
		out := scrubAnswer(answer)
		object, err := firstObject(out)
		if err != nil {
			t.Errorf("%s: the scrubbed answer has no object: %v: %s", name, err, out)
			continue
		}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(object), &decoded); err != nil {
			t.Errorf("%s: the object does not decode: %v", name, err)
		}
		for _, secret := range []string{"hunter2", "abc123", "ab12cd", "known-answer-value-77"} {
			if strings.Contains(out, secret) {
				t.Errorf("%s: the secret %s is still in the answer: %s", name, secret, out)
			}
		}
	}
}

// answerCases are the cases of testdata/scrub_answer.json. evals/tests/test_scrub_answer.py
// runs the same file against the Python mirror of scrubAnswer.
type answerCases struct {
	Scrubbed []struct {
		Name string `json:"name"`
		In   string `json:"in"`
		Want string `json:"want"`
	} `json:"scrubbed"`
	Clean []string `json:"clean"`
}

// The strings of the JSON that a role reads pass the scrubber as text, not in their JSON
// form. A scrub of the JSON form missed a quoted value and took the word after an escaped
// line end or tab.
func TestScrubAnswerGivesTheOutputOfEachCase(t *testing.T) {
	raw, err := os.ReadFile("testdata/scrub_answer.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases answerCases
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("testdata/scrub_answer.json: %v", err)
	}
	for _, c := range cases.Scrubbed {
		if got := scrubAnswer(c.In); got != c.Want {
			t.Errorf("%s:\n got %s\nwant %s", c.Name, got, c.Want)
		}
	}
	for _, clean := range cases.Clean {
		if got := scrubAnswer(clean); got != clean {
			t.Errorf("clean answer changed: %q became %q", clean, got)
		}
	}
}

// A replacement must not take the mark of the end of thinking: the role then reads the
// draft before the mark.
func TestScrubAnswerKeepsTheMarkOfTheEndOfThinking(t *testing.T) {
	answer := `{"diagnosis":"a draft"} token=abc</think>{"diagnosis":"the answer"}`
	object, err := firstObject(scrubAnswer(answer))
	if err != nil || object != `{"diagnosis":"the answer"}` {
		t.Errorf("the role reads %q, %v; want the object after the mark", object, err)
	}
}
