package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWordlistNoteNamesInstalledFiles pins the "found" branch: only files that
// actually exist are advertised, and the path is absolute so `-w` works from any
// working directory.
func TestWordlistNoteNamesInstalledFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "common.txt"), []byte("admin\napi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := WordlistDirs
	WordlistDirs = []string{dir}
	defer func() { WordlistDirs = old }()

	note := wordlistNote()
	if !strings.Contains(note, "common.txt") {
		t.Fatalf("existing wordlist not advertised: %q", note)
	}
	if !strings.Contains(note, dir) {
		t.Errorf("note must carry the absolute path so -w works regardless of cwd: %q", note)
	}
	if strings.Contains(note, "params.txt") {
		t.Errorf("advertised a file that does not exist: %q", note)
	}
}

// TestWordlistNoteStatesAbsence: an empty install must SAY so. Silence is what
// sends the worker back to hunting for seclists and makes the planner read the
// misses as the direction being hard rather than the machine being bare.
func TestWordlistNoteStatesAbsence(t *testing.T) {
	old := WordlistDirs
	WordlistDirs = []string{filepath.Join(t.TempDir(), "missing")}
	defer func() { WordlistDirs = old }()

	note := wordlistNote()
	if note == "" {
		t.Fatal("no wordlists installed must still produce a line — silence re-arms the seclists hunt")
	}
	for _, want := range []string{"没有", "seclists", "nuclei", "subfinder"} {
		if !strings.Contains(note, want) {
			t.Errorf("absence note missing %q: %s", want, note)
		}
	}
}

// TestWordlistNotePrefersFirstDir: <data>/wordlists wins over the repo copy, so an
// operator's full SecLists shadows the bundled subset instead of merging with it.
func TestWordlistNotePrefersFirstDir(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(first, "common.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(second, "common.txt"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	old := WordlistDirs
	WordlistDirs = []string{first, second}
	defer func() { WordlistDirs = old }()

	note := wordlistNote()
	if !strings.Contains(note, first) {
		t.Errorf("first dir should win: %s", note)
	}
	if strings.Contains(note, second) {
		t.Errorf("second dir must not appear when the first already has the file: %s", note)
	}
}

// TestEnvCapabilityNoteIncludesWordlists checks the block is reachable through the
// exported entry point agents actually read.
func TestEnvCapabilityNoteIncludesWordlists(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "subdomains-5000.txt"), []byte("www\nmail\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := WordlistDirs
	WordlistDirs = []string{dir}
	defer func() { WordlistDirs = old }()

	if note := EnvCapabilityNote(); !strings.Contains(note, "subdomains-5000.txt") {
		t.Errorf("EnvCapabilityNote() does not carry the wordlist block:\n%s", note)
	}
}
