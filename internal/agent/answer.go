package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/scrub"
)

// endOfThinking is the mark that some models with a thinking mode leave in the answer. An
// object before the mark can be a draft of the object after it.
const endOfThinking = "</think>"

// firstObject returns the first JSON object in the answer of a model: the text from the
// first opening brace to the brace that closes it. It ignores the text before and after the
// object, because some models put the object in a code fence, repeat it, or add a remark.
// When an object starts after the last mark endOfThinking, the function reads that object.
// When no object starts after the last mark, it reads the text before the mark.
// An answer with no brace, or with an object that is not complete, is an error. The caller
// checks the fields of the object.
func firstObject(content string) (string, error) {
	start, end, err := objectSpan(content)
	if err != nil {
		return "", err
	}
	return content[start:end], nil
}

// objectSpan returns the start and the end in content of the object that firstObject reads.
func objectSpan(content string) (start, end int, err error) {
	offset := 0
	if before, after, found := cutLast(content, endOfThinking); found {
		content = before
		if strings.Contains(after, "{") {
			offset, content = len(before)+len(endOfThinking), after
		}
	}
	start = strings.IndexByte(content, '{')
	if start < 0 {
		return 0, 0, errors.New("the answer has no JSON object")
	}
	decoder := json.NewDecoder(strings.NewReader(content[start:]))
	var object json.RawMessage
	if err := decoder.Decode(&object); err != nil {
		return 0, 0, fmt.Errorf("the JSON object in the answer is not complete: %w", err)
	}
	start += offset
	return start, start + int(decoder.InputOffset()), nil
}

// cutLast splits text around the last mark in it.
func cutLast(text, mark string) (before, after string, found bool) {
	at := strings.LastIndex(text, mark)
	if at < 0 {
		return text, "", false
	}
	return text[:at], text[at+len(mark):], true
}

// scrubAnswer removes secrets from an answer of a model, or from the arguments of a tool
// call. The JSON that a role reads passes scrub.JSON, which reads the text of each string
// and not its JSON form: a quoted key in a string is a quoted key, an escaped line end is
// a line end, and a replacement stays inside its string. That JSON is the whole answer
// when the answer is one JSON value, as the arguments of a tool call are, and otherwise
// the object that firstObject reads. The text around that object passes scrub.Text, each
// part between two marks endOfThinking alone, so that no replacement takes a mark. JSON
// that holds no secret stays as the model wrote it.
func scrubAnswer(content string) string {
	if scrubbed, err := scrub.JSON([]byte(content)); err == nil {
		return unlessSame(content, string(scrubbed))
	}
	start, end, err := objectSpan(content)
	if err != nil {
		return scrubText(content)
	}
	object := content[start:end]
	scrubbed, err := scrub.JSON([]byte(object))
	if err != nil {
		return scrubText(content)
	}
	return scrubText(content[:start]) + unlessSame(object, string(scrubbed)) +
		scrubText(content[end:])
}

// scrubText scrubs each part of text between two marks endOfThinking, and keeps the marks.
func scrubText(text string) string {
	parts := strings.Split(text, endOfThinking)
	for i, part := range parts {
		parts[i] = scrub.Text(part)
	}
	return strings.Join(parts, endOfThinking)
}

// unlessSame returns the JSON text written by the model when the scrubbed JSON text holds
// the same tokens in the same order, and the scrubbed text when a token differs.
func unlessSame(written, scrubbed string) string {
	left := json.NewDecoder(strings.NewReader(written))
	right := json.NewDecoder(strings.NewReader(scrubbed))
	left.UseNumber()
	right.UseNumber()
	for {
		a, errA := left.Token()
		b, errB := right.Token()
		if errA != nil || errB != nil {
			if errors.Is(errA, io.EOF) && errors.Is(errB, io.EOF) {
				return written
			}
			return scrubbed
		}
		if a != b {
			return scrubbed
		}
	}
}
