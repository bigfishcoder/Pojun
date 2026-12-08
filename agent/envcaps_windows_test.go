//go:build windows

package agent

import (
	"strings"
	"testing"
)

// TestWindowsShellNote pins the facts the Bash tool advertises on a native
// Windows host. If this block silently empties out, every agent falls back to
// guessing the shell — which is exactly what produced PowerShell commands fed
// to bash and WSL /mnt/d paths that do not exist here. Both failure modes look
// like "the method failed" to the worker, and the planner then retires a
// direction that was never actually tested.
func TestWindowsShellNote(t *testing.T) {
	note := EnvCapabilityNote()
	if note == "" {
		t.Fatal("EnvCapabilityNote() is empty on Windows; agents get no shell facts")
	}
	for _, want := range []string{
		"Shell 环境",   // the block is present at all
		"/mnt/d",      // warns against WSL paths
		"bash -lc",    // warns against double-wrapping the shell
		"已在 PATH 中",  // names the CLIs that actually exist
	} {
		if !strings.Contains(note, want) {
			t.Errorf("note missing %q\n---\n%s", want, note)
		}
	}
	if !strings.Contains(note, GitBashExecutableOrEmpty()) {
		t.Logf("note does not name the resolved bash (%q); harmless if no bash is installed\n%s",
			GitBashExecutableOrEmpty(), note)
	}
	t.Logf("note:\n%s", note)
}

// GitBashExecutableOrEmpty exposes gitBashPath to the test without exporting it
// to the rest of the package surface.
func GitBashExecutableOrEmpty() string { return gitBashPath() }

// TestProbeCLIToolsReportsSomething guards the probe against a silent empty
// result: an all-missing list would tell the model nothing is installed, which
// is worse than saying nothing.
func TestProbeCLIToolsReportsSomething(t *testing.T) {
	have, missing := probeCLITools()
	if len(have) == 0 && len(missing) == 0 {
		t.Fatal("probeCLITools returned nothing at all")
	}
	t.Logf("have=%d missing=%d", len(have), len(missing))
}
