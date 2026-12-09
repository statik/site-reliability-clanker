package ownsettings

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// FileName is the name of the file of the settings in the data directory of the local
// target.
const FileName = "secrets.env"

// File keeps the settings on the local target, as lines NAME=value of secrets.env in the
// data directory, which the core reads when it starts. A variable of the environment, or a
// line of .env in the source directory, wins over the file.
//
// A write keeps the other lines as they are. It replaces the file at once: it writes a new
// file with mode 0600 in the same directory, and renames it over the old one.
type File struct {
	path string
	mu   sync.Mutex
}

// NewFile returns the writer of secrets.env in the data directory.
func NewFile(dataDir string) *File {
	return &File{path: filepath.Join(dataDir, FileName)}
}

// Put writes the line of the setting name. It takes the place of the first line of the
// setting, and the file keeps no other line of it.
func (f *File) Put(_ context.Context, name, value string) error {
	if err := checkValue(name, value); err != nil {
		return err
	}
	return f.change(name, name+"="+value)
}

// Clear removes each line of the setting name. A file that does not exist has none.
func (f *File) Clear(_ context.Context, name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	return f.change(name, "")
}

// change replaces the lines of the setting name with line, or removes them when line is
// empty, and writes the file when it changed.
func (f *File) change(name, line string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, err := os.ReadFile(f.path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read %s: %w", f.path, err)
	}
	lines, found := replaceLines(splitLines(string(data)), name, line)
	if !found && line == "" {
		return nil
	}
	return f.write(lines)
}

// splitLines returns the lines of the file, without the end of the last line.
func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

// replaceLines puts line in the place of the first line of the setting name, drops the
// others, and appends line when the file has none. An empty line drops them all. It reports
// whether the file had a line of the setting.
func replaceLines(lines []string, name, line string) ([]string, bool) {
	kept := make([]string, 0, len(lines)+1)
	found := false
	for _, old := range lines {
		if lineName(old) != name {
			kept = append(kept, old)
			continue
		}
		if !found && line != "" {
			kept = append(kept, line)
		}
		found = true
	}
	if !found && line != "" {
		kept = append(kept, line)
	}
	return kept, found
}

// lineName returns the name of the setting of a line as the core reads secrets.env: the text
// before the first "=", without spaces. A comment or a line without "=" has none.
func lineName(line string) string {
	line = strings.TrimSpace(line)
	name, _, found := strings.Cut(line, "=")
	if !found || strings.HasPrefix(line, "#") {
		return ""
	}
	return strings.TrimSpace(name)
}

// write replaces the file with the lines: a new file in the same directory, then a rename.
func (f *File) write(lines []string) error {
	temp, err := os.CreateTemp(filepath.Dir(f.path), ".secrets.env-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", f.path, err)
	}
	defer os.Remove(temp.Name())
	text := ""
	if len(lines) > 0 {
		text = strings.Join(lines, "\n") + "\n"
	}
	err = fill(temp, text)
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(temp.Name(), f.path)
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", f.path, err)
	}
	return nil
}

// fill gives the new file the mode 0600 and the text, and puts the text on the disk.
func fill(temp *os.File, text string) error {
	if err := temp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := temp.WriteString(text); err != nil {
		return err
	}
	return temp.Sync()
}
