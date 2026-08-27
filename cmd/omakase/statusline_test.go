package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Yuncun/omakase-harness/internal/hook"
	"github.com/Yuncun/omakase-harness/internal/state"
)

// harnessRepo builds a temp git repo with a minimal installed, hooked, clean
// overlay: one enabled placed file whose ledger hash matches, the gate-hook
// dispatchers in the shared hooks dir, and a stable binary copy behind them
// (isolated XDG_CACHE_HOME).
func harnessRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		// Background maintenance off: a detached auto-gc can still be writing
		// .git/objects when TempDir cleanup deletes the tree (flaked in CI).
		cmd := exec.Command("git", append([]string{"-c", "gc.auto=0", "-c", "maintenance.auto=false"}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q", "-b", "main")
	git("config", "user.email", "t@t")
	git("config", "user.name", "t")
	git("config", "commit.gpgsign", "false")

	write := func(rel, content string) {
		t.Helper()
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".omakase/VERSION", "0.18.1\n")
	for _, h := range []string{"pre-commit", "pre-push"} {
		if err := hook.Write(filepath.Join(dir, ".git", "hooks"), h); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	stable := hook.StableBinPath()
	if err := os.MkdirAll(filepath.Dir(stable), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stable, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	omk := filepath.Join(dir, ".git", "omakase")
	if err := os.MkdirAll(omk, 0o755); err != nil {
		t.Fatal(err)
	}
	rows := []state.PlacedRow{{
		Rel:  ".omakase/VERSION",
		Hash: state.HashOf(filepath.Join(dir, ".omakase/VERSION")),
	}}
	if err := state.WritePlaced(filepath.Join(omk, "placed.tsv"), rows); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestStatuslineVerbRendersFromClaudeStdin(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	repo := harnessRepo(t)
	stdin := strings.NewReader(`{"model":{"display_name":"x"},"workspace":{"current_dir":` + jsonStr(repo) + `}}`)
	var out bytes.Buffer
	if code := runStatusline(stdin, &out); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	got := out.String()
	if !strings.Contains(got, "🥡 "+filepath.Base(repo)) || !strings.Contains(got, "⎇main") || !strings.Contains(got, "✓") {
		t.Fatalf("segment = %q", got)
	}
}

func TestStatuslineVerbTopLevelCwdKey(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	repo := harnessRepo(t)
	var out bytes.Buffer
	runStatusline(strings.NewReader(`{"cwd":`+jsonStr(repo)+`}`), &out)
	if !strings.Contains(out.String(), filepath.Base(repo)) {
		t.Fatalf("segment = %q", out.String())
	}
}

func TestStatuslineVerbDarkOutsideARepo(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	if code := runStatusline(strings.NewReader(`{"cwd":`+jsonStr(dir)+`}`), &out); code != 0 || out.Len() != 0 {
		t.Fatalf("outside a repo: exit=%d out=%q, want 0 and empty", code, out.String())
	}
}

func TestStatuslineVerbGarbageStdinFallsBackToGetwd(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	repo := harnessRepo(t)
	t.Chdir(repo)
	var out bytes.Buffer
	if code := runStatusline(strings.NewReader("not json at all"), &out); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if !strings.Contains(out.String(), filepath.Base(repo)) {
		t.Fatalf("segment = %q", out.String())
	}
}

// jsonStr quotes s as a JSON string (paths may contain backslashes on some
// platforms; keep the fixtures honest).
func jsonStr(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// Copilot CLI's stdin shape: snake_case JSON with a top-level cwd plus keys
// we ignore (context_window, model, cost). The existing top-level-cwd
// fallback carries it (#85 Copilot arm) — this vector pins the real payload
// shape so a parser change can't silently drop the host.
func TestStatuslineVerbCopilotStdinShape(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	repo := harnessRepo(t)
	stdin := strings.NewReader(`{"cwd":` + jsonStr(repo) + `,"context_window":{"used":1000,"max":200000},"model":{"display_name":"gpt"},"cost":{"total_usd":0.01}}`)
	var out bytes.Buffer
	if code := runStatusline(stdin, &out); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if !strings.Contains(out.String(), filepath.Base(repo)) {
		t.Fatalf("segment = %q", out.String())
	}
}

// A human running `omakase statusline` by hand must never sit waiting for
// EOF: a terminal (character-device) stdin is not read at all.
func TestReadHostJSONSkipsCharacterDeviceStdin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no /dev/null character device")
	}
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if got := readHostJSON(f); got != nil {
		t.Errorf("readHostJSON(terminal-ish stdin) = %v, want nil", got)
	}
}

// Whatever stdin does, the segment degrades to the process cwd instead of
// failing the host's bar.
func TestReadHostJSONDegradesToNil(t *testing.T) {
	cases := []struct {
		name string
		in   io.Reader
	}{
		{"read error", errReader{}},
		{"not JSON", strings.NewReader("not json at all")},
		{"JSON but not an object", strings.NewReader(`["cwd"]`)},
		{"empty", strings.NewReader("")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := readHostJSON(tc.in); got != nil {
				t.Errorf("readHostJSON = %v, want nil", got)
			}
		})
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("stdin exploded") }

// An oversized payload is capped rather than read whole; the cap must not
// turn a well-formed prefix into a usable-looking object.
func TestReadHostJSONCapsHugeStdin(t *testing.T) {
	huge := `{"cwd":"/tmp","pad":"` + strings.Repeat("x", 2<<20) + `"}`
	if got := readHostJSON(strings.NewReader(huge)); got != nil {
		t.Errorf("readHostJSON on a truncated payload = %v, want nil", got)
	}
}

func TestCwdFromHostJSON(t *testing.T) {
	cases := []struct {
		name string
		m    map[string]any
		want string
	}{
		{"nil", nil, ""},
		{"workspace current_dir wins", map[string]any{
			"workspace": map[string]any{"current_dir": "/a", "project_dir": "/b"}, "cwd": "/c"}, "/a"},
		{"workspace project_dir fallback", map[string]any{
			"workspace": map[string]any{"project_dir": "/b"}, "cwd": "/c"}, "/b"},
		{"top-level cwd", map[string]any{"cwd": "/c"}, "/c"},
		{"empty strings are absent", map[string]any{
			"workspace": map[string]any{"current_dir": ""}, "cwd": ""}, ""},
		{"wrong types are absent", map[string]any{"workspace": 7, "cwd": 7}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := cwdFromHostJSON(tc.m); got != tc.want {
				t.Errorf("cwdFromHostJSON = %q, want %q", got, tc.want)
			}
		})
	}
}

// The hook-time scripts scrub the same vars: a repo-pinning git env leaked
// by the hosting session would make every git call judge the wrong repo.
func TestScrubGitEnvDropsRepoPinningVars(t *testing.T) {
	for _, v := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE"} {
		t.Setenv(v, "/elsewhere")
	}
	scrubGitEnv()
	for _, v := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE"} {
		if _, ok := os.LookupEnv(v); ok {
			t.Errorf("%s survived scrubGitEnv", v)
		}
	}
}
