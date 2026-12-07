package scrub

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// JSON returns the JSON text data with each string in it scrubbed by Text: each key, and
// each value with its key, so that a value under a key such as "password" goes as it does
// in a line of text. The rules read the text of a string and not its JSON form: an escaped
// quote is a quote and an escaped line end is a line end, and a replacement stays inside
// its string. A number, true, false and null are not text, and they stay. The keys keep
// their order, and the output is compact JSON with each string in the form of json.Marshal.
func JSON(data []byte) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var out bytes.Buffer
	if err := scrubValue(decoder, &out, ""); err != nil {
		return nil, fmt.Errorf("scrub the JSON text: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("scrub the JSON text: more text follows the first value")
	}
	return out.Bytes(), nil
}

// scrubValue writes the next value of the decoder with its strings scrubbed. A string has
// the key before it as its name, and a string with no key has the empty name.
func scrubValue(decoder *json.Decoder, out *bytes.Buffer, name string) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	switch value := token.(type) {
	case json.Delim:
		if value == '{' {
			return scrubObject(decoder, out)
		}
		return scrubArray(decoder, out)
	case string:
		writeString(out, named(name, value))
	case json.Number:
		out.WriteString(value.String())
	case bool:
		out.WriteString(strconv.FormatBool(value))
	default:
		out.WriteString("null")
	}
	return nil
}

// scrubObject writes the members of an object after its opening brace, and the closing
// brace.
func scrubObject(decoder *json.Decoder, out *bytes.Buffer) error {
	out.WriteByte('{')
	for first := true; decoder.More(); first = false {
		if !first {
			out.WriteByte(',')
		}
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		// The decoder gives a string for each key of an object.
		key, _ := token.(string)
		writeString(out, Text(key))
		out.WriteByte(':')
		if err := scrubValue(decoder, out, key); err != nil {
			return err
		}
	}
	out.WriteByte('}')
	_, err := decoder.Token()
	return err
}

// scrubArray writes the items of an array after its opening bracket, and the closing
// bracket. An item has no name.
func scrubArray(decoder *json.Decoder, out *bytes.Buffer) error {
	out.WriteByte('[')
	for first := true; decoder.More(); first = false {
		if !first {
			out.WriteByte(',')
		}
		if err := scrubValue(decoder, out, ""); err != nil {
			return err
		}
	}
	out.WriteByte(']')
	_, err := decoder.Token()
	return err
}

// named scrubs the text of a value under the key name. The scrubber reads the name before
// the text, as in a line "name: text". When a replacement takes a part of the name, the
// text is scrubbed alone.
func named(name, text string) string {
	if name == "" {
		return Text(text)
	}
	prefix := name + ": "
	if out, kept := strings.CutPrefix(Text(prefix+text), prefix); kept {
		return out
	}
	return Text(text)
}

// writeString writes s as json.Marshal writes a string: it escapes a quote, a backslash,
// <, >, & and the control characters.
func writeString(out *bytes.Buffer, s string) {
	// json.Marshal of a string has no error.
	encoded, _ := json.Marshal(s)
	out.Write(encoded)
}
