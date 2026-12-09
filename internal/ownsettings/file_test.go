package ownsettings_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/ownsettings"
)

// dataDir returns a data directory with secrets.env holding text, or with no file for "".
func dataDir(t *testing.T, text string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "secrets.env")
	if text != "" {
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir, file
}

func read(t *testing.T, file string) string {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The first write makes secrets.env, which only the user can read, and leaves no other file.
func TestPutMakesSecretsEnvForTheUserOnly(t *testing.T) {
	dir, file := dataDir(t, "")
	if err := ownsettings.NewFile(dir).Put(t.Context(), ownsettings.SlackBotToken,
		botToken); err != nil {
		t.Fatal(err)
	}
	if got := read(t, file); got != "CLANKER_SLACK_BOT_TOKEN="+botToken+"\n" {
		t.Errorf("secrets.env = %q", got)
	}
	info, err := os.Stat(file)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, error %v: want 0600", info.Mode().Perm(), err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("the directory has %d files, want 1", len(entries))
	}
}

// A write keeps the other lines as they are, replaces the first line of the setting and
// drops the others. A file of mode 0644 becomes 0600.
func TestPutKeepsTheOtherLinesAndReplacesTheSetting(t *testing.T) {
	dir, file := dataDir(t, "# my settings\nOPENROUTER_API_KEY=sk-1\n\n"+
		" CLANKER_SLACK_CHANNEL = C-OLD\nCLANKER_SLACK_CHANNELS=keep\n"+
		"#CLANKER_SLACK_CHANNEL=commented\nCLANKER_SLACK_CHANNEL=C-OLD-2\nlast line no end")
	if err := ownsettings.NewFile(dir).Put(t.Context(), ownsettings.SlackChannel,
		"C0123456789"); err != nil {
		t.Fatal(err)
	}
	want := "# my settings\nOPENROUTER_API_KEY=sk-1\n\nCLANKER_SLACK_CHANNEL=C0123456789\n" +
		"CLANKER_SLACK_CHANNELS=keep\n#CLANKER_SLACK_CHANNEL=commented\nlast line no end\n"
	if got := read(t, file); got != want {
		t.Errorf("secrets.env =\n%s\nwant\n%s", got, want)
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, error %v: want 0600", info.Mode().Perm(), err)
	}
}

func TestClearRemovesEachLineOfTheSetting(t *testing.T) {
	dir, file := dataDir(t, "CLANKER_SLACK_APP_TOKEN=xapp-1\nKEEP=1\nCLANKER_SLACK_APP_TOKEN=x\n")
	if err := ownsettings.NewFile(dir).Clear(t.Context(), ownsettings.SlackAppToken); err != nil {
		t.Fatal(err)
	}
	if got := read(t, file); got != "KEEP=1\n" {
		t.Errorf("secrets.env = %q", got)
	}
}

// A Clear of a setting that the file does not have changes nothing and makes no file.
func TestClearWithoutTheSettingWritesNothing(t *testing.T) {
	dir, file := dataDir(t, "")
	writer := ownsettings.NewFile(dir)
	if err := writer.Clear(t.Context(), ownsettings.SlackAppToken); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("Clear made secrets.env: %v", err)
	}
	dir, file = dataDir(t, "KEEP=1")
	if err := os.Chmod(file, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := ownsettings.NewFile(dir).Clear(t.Context(), ownsettings.SlackAppToken); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(file); read(t, file) != "KEEP=1" || info.Mode().Perm() != 0o640 {
		t.Errorf("Clear rewrote the file: %q, mode %v", read(t, file), info.Mode().Perm())
	}
}

// A failed write names the file, keeps the file before, and leaves no new file.
func TestAFailedWriteOfTheFileKeepsTheFileBefore(t *testing.T) {
	dir, file := dataDir(t, "KEEP=1\n")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	err := ownsettings.NewFile(dir).Put(t.Context(), ownsettings.SlackBotToken, botToken)
	if err == nil || !strings.Contains(err.Error(), "write "+file) ||
		strings.Contains(err.Error(), botToken) {
		t.Errorf("Put() = %v", err)
	}
	if got := read(t, file); got != "KEEP=1\n" {
		t.Errorf("secrets.env = %q", got)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("the directory has %d files, want 1", len(entries))
	}
}

func TestAWriteOfAFileThatCannotBeReadFails(t *testing.T) {
	dir, file := dataDir(t, "")
	if err := os.Mkdir(file, 0o700); err != nil {
		t.Fatal(err)
	}
	err := ownsettings.NewFile(dir).Put(t.Context(), ownsettings.SlackBotToken, botToken)
	if err == nil || !strings.Contains(err.Error(), "read "+file) {
		t.Errorf("Put() = %v", err)
	}
}

// Writes at the same time each keep their line.
func TestWritesAtTheSameTimeKeepEachLine(t *testing.T) {
	dir, file := dataDir(t, "")
	writer := ownsettings.NewFile(dir)
	done := make(chan error)
	for _, name := range ownsettings.Names() {
		go func() { done <- writer.Put(t.Context(), name, "value-of-"+name) }()
	}
	for range ownsettings.Names() {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range ownsettings.Names() {
		if !strings.Contains(read(t, file), name+"=value-of-"+name+"\n") {
			t.Errorf("secrets.env has no line of %s: %q", name, read(t, file))
		}
	}
}
