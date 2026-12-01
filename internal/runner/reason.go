package runner

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// maxReason is the largest size in bytes of the reason that the error of a failed tofu
// command quotes from its output. The job log keeps all of the output.
const maxReason = 1500

// colorCode matches the escape sequences that color the output of tofu without -no-color.
var colorCode = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// failureReason returns why a tofu command failed, from its output, in at most maxReason
// bytes and without color codes.
//
// When the output has error diagnostics, the reason is the text from the first line that
// starts with "Error: " to the end. A diagnostic in the frame of colored output, "│ Error: ",
// counts too. When that text is too long, the reason keeps whole lines from its start and
// ends with a note of how many more lines the job log has. When the output has no error
// diagnostic, the reason is the end of the output, from the start of a line.
//
// The reason cuts a line only when that one line is longer than the limit. In a diagnostic
// it then cuts between two words, so that it keeps no part of an ID or of an encoded
// message: the decoder of AWS access denials would read that part as a whole one.
func failureReason(output string) string {
	text := strings.TrimSpace(colorCode.ReplaceAllString(output, ""))
	lines := strings.Split(text, "\n")
	first := slices.IndexFunc(lines, isErrorLine)
	if first < 0 {
		return lastLines(lines)
	}
	return firstLines(lines[first:])
}

func isErrorLine(line string) bool {
	return strings.HasPrefix(strings.TrimPrefix(line, "│ "), "Error: ")
}

// firstLines returns the lines from the start that fit in maxReason, with a note of the
// lines that it leaves out.
func firstLines(lines []string) string {
	text := strings.Join(lines, "\n")
	if len(text) <= maxReason {
		return text
	}
	room := maxReason - len("\n") - len(moreLines(len(lines)))
	kept, size := 0, 0
	for kept < len(lines) && size+len(lines[kept]) <= room {
		size += len(lines[kept]) + len("\n")
		kept++
	}
	head := strings.TrimSpace(strings.Join(lines[:kept], "\n"))
	if kept == 0 {
		head = wordsBefore(lines[0], room-len(" …")) + " …"
		kept = 1
	}
	if kept == len(lines) {
		return head
	}
	return head + "\n" + moreLines(len(lines)-kept)
}

func moreLines(n int) string {
	if n == 1 {
		return "… 1 more line in the job log"
	}
	return fmt.Sprintf("… %d more lines in the job log", n)
}

// wordsBefore returns the start of a line in at most limit bytes. It ends before a space
// when the start has one, and otherwise at the start of a character.
func wordsBefore(line string, limit int) string {
	if space := strings.LastIndexByte(line[:limit+1], ' '); space > 0 {
		return strings.TrimRight(line[:space], " ")
	}
	for limit > 0 && !utf8.RuneStart(line[limit]) {
		limit--
	}
	return line[:limit]
}

// lastLines returns the lines at the end that fit in maxReason. When the last line alone is
// longer, it returns the end of that line after "…", from the start of a character.
func lastLines(lines []string) string {
	first, size := len(lines), 0
	for first > 0 && size+len(lines[first-1]) <= maxReason {
		size += len(lines[first-1]) + len("\n")
		first--
	}
	if first == len(lines) {
		line := lines[first-1]
		from := len(line) - (maxReason - len("… "))
		for from < len(line) && !utf8.RuneStart(line[from]) {
			from++
		}
		return "… " + line[from:]
	}
	return strings.TrimSpace(strings.Join(lines[first:], "\n"))
}
