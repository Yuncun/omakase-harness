package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// wireHome builds a fake HOME with the given host dirs and optional
// pre-existing settings content, and points HOME at it. XDG_CACHE_HOME is
// cleared so the wire target resolves under this HOME, not the developer's
// real cache dir.
func wireHome(t *testing.T, hosts map[string]string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // Windows os.UserHomeDir
	t.Setenv("XDG_CACHE_HOME", "")
	for host, settings := range hosts {
		dir := filepath.Join(home, host)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if settings != "" {
			if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(settings), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	return home
}

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("parse %s: %v\n%s", path, err, b)
	}
	return m
}

// A host dir with no settings file gets one written: the statusLine block
// pointing at the machine-wide binary; no backup (nothing existed).
func TestWireFreshClaude(t *testing.T) {
	home := wireHome(t, map[string]string{".claude": ""})
	var out, errB bytes.Buffer
	if code := runWire(&out, &errB); code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, errB.String())
	}
	path := filepath.Join(home, ".claude", "settings.json")
	m := readJSON(t, path)
	sl, ok := m["statusLine"].(map[string]any)
	if !ok {
		t.Fatalf("statusLine missing: %v", m)
	}
	// Derived via the product helpers: on Windows the path is slash-form
	// and ends .exe, on Unix it is the plain joined path.
	wantCmd := wireCmd(stableWireBin(home))
	if sl["command"] != wantCmd || sl["type"] != "command" {
		t.Fatalf("statusLine block = %v, want command %q", sl, wantCmd)
	}
	if sl["refreshInterval"] != float64(10) {
		t.Fatalf("refreshInterval = %v, want 10", sl["refreshInterval"])
	}
	if _, err := os.Stat(path + ".omakase-bak"); !os.IsNotExist(err) {
		t.Fatal("no backup expected when no settings file existed")
	}
}

// The same fresh wire also lands the SessionStart heal hook (#211): one
// guarded command entry pointing at the stable binary. Claude Code only.
func TestWireWiresSessionStartHeal(t *testing.T) {
	home := wireHome(t, map[string]string{".claude": "", ".copilot": ""})
	var out, errB bytes.Buffer
	runWire(&out, &errB)
	m := readJSON(t, filepath.Join(home, ".claude", "settings.json"))
	hooks, ok := m["hooks"].(map[string]any)
	if !ok {
		t.Fatalf("hooks missing: %v", m)
	}
	ss, ok := hooks["SessionStart"].([]any)
	if !ok || len(ss) != 1 {
		t.Fatalf("SessionStart = %v, want one entry", hooks["SessionStart"])
	}
	cmd := ss[0].(map[string]any)["hooks"].([]any)[0].(map[string]any)["command"].(string)
	// The command derives the stable-bin path from the ENVIRONMENT at
	// session time (never a baked absolute path — that went stale when
	// HOME/XDG_CACHE_HOME moved, and its interpolation was an sh-quoting
	// hazard), and self-guards on the binary existing.
	if runtime.GOOS == "windows" {
		shell := ss[0].(map[string]any)["hooks"].([]any)[0].(map[string]any)["shell"]
		if cmd != healCmdWindows || shell != "powershell" {
			t.Fatalf("heal entry = %q shell=%v, want the pinned PowerShell form", cmd, shell)
		}
	} else if !strings.Contains(cmd, `${XDG_CACHE_HOME:-$HOME/.cache}/omakase/bin/current/omakase`) ||
		!strings.Contains(cmd, "hook session-start") ||
		!strings.Contains(cmd, "[ -x ") || !strings.HasSuffix(cmd, "|| true") {
		t.Fatalf("heal command = %q, want the env-derived guarded invocation", cmd)
	}
	if strings.Contains(cmd, home) {
		t.Fatalf("heal command bakes in an absolute path: %q", cmd)
	}
	// Copilot CLI does not run SessionStart hooks — no hooks key there.
	if _, has := readJSON(t, filepath.Join(home, ".copilot", "settings.json"))["hooks"]; has {
		t.Fatal("Copilot settings must not get a hooks key")
	}
}

// A user's existing SessionStart hooks are appended to, never replaced —
// and an occupied statusline slot doesn't block the heal hook.
func TestWireAppendsToExistingSessionStartHooks(t *testing.T) {
	prior := `{"statusLine":{"type":"command","command":"mybar"},"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"echo hi"}]}]}}`
	home := wireHome(t, map[string]string{".claude": prior})
	var out, errB bytes.Buffer
	runWire(&out, &errB)
	m := readJSON(t, filepath.Join(home, ".claude", "settings.json"))
	if m["statusLine"].(map[string]any)["command"] != "mybar" {
		t.Fatalf("existing bar was touched: %v", m["statusLine"])
	}
	ss := m["hooks"].(map[string]any)["SessionStart"].([]any)
	if len(ss) != 2 {
		t.Fatalf("SessionStart = %v, want the user's entry plus ours", ss)
	}
	if ss[0].(map[string]any)["hooks"].([]any)[0].(map[string]any)["command"] != "echo hi" {
		t.Fatalf("user's hook not preserved first: %v", ss[0])
	}
}

// A settings file holding literal `null` parses to a nil map — wiring
// must treat it as empty, not panic (json.Unmarshal leaves the map nil).
func TestWireToleratesNullSettings(t *testing.T) {
	home := wireHome(t, map[string]string{".claude": "null"})
	var out, errB bytes.Buffer
	if code := runWire(&out, &errB); code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, errB.String())
	}
	m := readJSON(t, filepath.Join(home, ".claude", "settings.json"))
	if _, has := m["statusLine"]; !has {
		t.Fatalf("statusLine missing after null-settings wire: %v", m)
	}
	if _, has := m["hooks"]; !has {
		t.Fatalf("heal hook missing after null-settings wire: %v", m)
	}
}

// `"hooks": null` is absent, not unextendable — it must wire, not
// complain forever.
func TestWireTreatsNullHooksAsAbsent(t *testing.T) {
	home := wireHome(t, map[string]string{".claude": `{"hooks":null}`})
	var out, errB bytes.Buffer
	runWire(&out, &errB)
	if errB.Len() != 0 {
		t.Fatalf("null hooks refused: %q", errB.String())
	}
	m := readJSON(t, filepath.Join(home, ".claude", "settings.json"))
	hooks, ok := m["hooks"].(map[string]any)
	if !ok || hooks["SessionStart"] == nil {
		t.Fatalf("heal not wired over null hooks: %v", m["hooks"])
	}
}

// A hooks key we cannot safely extend is refused loudly and the heal is
// skipped — but the statusline half still wires.
func TestWireRefusesUnextendableHooksShape(t *testing.T) {
	prior := `{"hooks":"what"}`
	home := wireHome(t, map[string]string{".claude": prior})
	var out, errB bytes.Buffer
	runWire(&out, &errB)
	if !strings.Contains(errB.String(), "hooks is not an object") {
		t.Fatalf("no loud refusal: %q", errB.String())
	}
	m := readJSON(t, filepath.Join(home, ".claude", "settings.json"))
	if m["hooks"] != "what" {
		t.Fatalf("unextendable hooks value was touched: %v", m["hooks"])
	}
	if _, has := m["statusLine"]; !has {
		t.Fatal("statusline half should still have wired")
	}
}

// Existing settings without a statusLine: wired, other keys preserved,
// backup written.
func TestWirePreservesExistingKeysAndBacksUp(t *testing.T) {
	prior := `{"model":"opus","hooks":{"Stop":[]}}`
	home := wireHome(t, map[string]string{".claude": prior})
	var out, errB bytes.Buffer
	runWire(&out, &errB)
	path := filepath.Join(home, ".claude", "settings.json")
	m := readJSON(t, path)
	if m["model"] != "opus" {
		t.Fatalf("existing key lost: %v", m)
	}
	if _, ok := m["statusLine"]; !ok {
		t.Fatalf("statusLine missing: %v", m)
	}
	bak, err := os.ReadFile(path + ".omakase-bak")
	if err != nil || string(bak) != prior {
		t.Fatalf("backup = %q, %v; want the prior bytes", bak, err)
	}
}

// A configured statusLine is never replaced — instructions instead. (The
// heal hook is already wired here so the bar is the only candidate write.)
func TestWireNeverClobbersAnExistingBar(t *testing.T) {
	prior := `{"statusLine":{"type":"command","command":"npx -y ccstatusline@latest"},"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"x hook session-start"}]}]}}`
	home := wireHome(t, map[string]string{".claude": prior})
	var out, errB bytes.Buffer
	runWire(&out, &errB)
	path := filepath.Join(home, ".claude", "settings.json")
	b, _ := os.ReadFile(path)
	if string(b) != prior {
		t.Fatalf("existing bar was touched:\n%s", b)
	}
	if !strings.Contains(out.String(), "already has a status line") {
		t.Fatalf("no manual instructions printed: %q", out.String())
	}
}

// Unparseable settings are refused loudly and left byte-identical.
func TestWireRefusesInvalidJSON(t *testing.T) {
	prior := `{broken`
	home := wireHome(t, map[string]string{".claude": prior})
	var out, errB bytes.Buffer
	runWire(&out, &errB)
	b, _ := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if string(b) != prior {
		t.Fatalf("broken settings were touched: %q", b)
	}
	if !strings.Contains(errB.String(), "not valid JSON") {
		t.Fatalf("no loud refusal: %q", errB.String())
	}
}

// The Copilot arm writes the statusLine block and nothing else — the old
// STATUS_LINE feature flag is gone from Copilot (GA since before 1.0.75,
// #164 C4), so --wire must not write dead config, and existing
// feature_flags content passes through untouched.
func TestWireCopilotArm(t *testing.T) {
	home := wireHome(t, map[string]string{".copilot": `{"feature_flags":{"enabled":["SOMETHING"]}}`})
	var out, errB bytes.Buffer
	runWire(&out, &errB)
	m := readJSON(t, filepath.Join(home, ".copilot", "settings.json"))
	if _, ok := m["statusLine"]; !ok {
		t.Fatalf("Copilot statusLine missing: %v", m)
	}
	sl := m["statusLine"].(map[string]any)
	if _, has := sl["refreshInterval"]; has {
		t.Fatalf("Copilot refreshes per-response; no refreshInterval expected: %v", sl)
	}
	enabled := m["feature_flags"].(map[string]any)["enabled"].([]any)
	if len(enabled) != 1 || enabled[0] != "SOMETHING" {
		t.Fatalf("feature_flags.enabled = %v, want the prior [SOMETHING] untouched (no STATUS_LINE write)", enabled)
	}
}

// A host whose config dir does not exist is skipped entirely — --wire
// creates no footprint for a host that is not on the machine.
func TestWireSkipsAbsentHosts(t *testing.T) {
	home := wireHome(t, map[string]string{".claude": ""})
	var out, errB bytes.Buffer
	runWire(&out, &errB)
	if _, err := os.Stat(filepath.Join(home, ".copilot")); !os.IsNotExist(err) {
		t.Fatal("--wire must not create ~/.copilot")
	}
}

// The wire block must point where the binary actually self-installs:
// hook.StableBinPath honors XDG_CACHE_HOME exactly as the dispatchers do.
// The old hardcoded ~/.cache went dark on XDG machines.
func TestWireHonorsXDGCacheHome(t *testing.T) {
	home := wireHome(t, map[string]string{".claude": ""})
	xdg := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", xdg)
	var out, errB bytes.Buffer
	runWire(&out, &errB)
	sl, ok := readJSON(t, filepath.Join(home, ".claude", "settings.json"))["statusLine"].(map[string]any)
	if !ok {
		t.Fatal("statusLine missing")
	}
	want := wireCmd(stableWireBin(home)) // honors the XDG override just set
	if sl["command"] != want {
		t.Fatalf("command = %v, want %q", sl["command"], want)
	}
}

// ---- wireAtInit: the wired-by-default half (#123 item 5) ----

// An empty slot is filled with the same block --wire writes, announced with
// the one wired line.
func TestInitWireFillsEmptySlot(t *testing.T) {
	home := wireHome(t, map[string]string{".claude": ""})
	var out, errB bytes.Buffer
	wireAtInit(&out, &errB)
	if _, ok := readJSON(t, filepath.Join(home, ".claude", "settings.json"))["statusLine"]; !ok {
		t.Fatal("statusLine missing after wireAtInit")
	}
	if !strings.Contains(out.String(), "statusLine") || !strings.Contains(out.String(), "written to") {
		t.Fatalf("wiring not announced: %q", out.String())
	}
	if errB.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", errB.String())
	}
}

// An occupied slot plus a wired heal hook is the machine steady state:
// byte-identical file and total silence — the add-it-by-hand teaching
// stays on the --wire verb.
func TestInitWireSilentWhenBarExists(t *testing.T) {
	prior := `{"statusLine":{"type":"command","command":"npx -y ccstatusline@latest"},"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"x hook session-start"}]}]}}`
	home := wireHome(t, map[string]string{".claude": prior})
	var out, errB bytes.Buffer
	wireAtInit(&out, &errB)
	b, _ := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if string(b) != prior {
		t.Fatalf("existing bar was touched:\n%s", b)
	}
	if out.Len() != 0 || errB.Len() != 0 {
		t.Fatalf("want total silence, got stdout=%q stderr=%q", out.String(), errB.String())
	}
}

// A machine with no host config dirs: silence, no writes.
func TestInitWireSilentWithNoHosts(t *testing.T) {
	wireHome(t, nil)
	var out, errB bytes.Buffer
	wireAtInit(&out, &errB)
	if out.Len() != 0 || errB.Len() != 0 {
		t.Fatalf("want total silence, got stdout=%q stderr=%q", out.String(), errB.String())
	}
}

// Broken settings JSON keeps the loud stderr refusal (never write what we
// cannot read) but stays a warning — the init itself is not failed.
func TestInitWireWarnsOnInvalidJSON(t *testing.T) {
	prior := `{broken`
	home := wireHome(t, map[string]string{".claude": prior})
	var out, errB bytes.Buffer
	wireAtInit(&out, &errB)
	b, _ := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if string(b) != prior {
		t.Fatalf("broken settings were touched: %q", b)
	}
	if !strings.Contains(errB.String(), "not valid JSON") {
		t.Fatalf("no loud refusal: %q", errB.String())
	}
}

// ---- the init verb end-to-end (dispatch-level gating) ----

// initFixtureRepo builds a committed git repo and chdirs in, points
// OMAKASE_PAYLOAD at a one-file payload, isolates HOME (with the given host
// dirs) and XDG_CACHE_HOME, and plants an executable stable-bin stub there
// so init's dispatcher-target check and closing verdict see a live exec
// target. Returns the fake HOME.
func initFixtureRepo(t *testing.T, hosts map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"}, {"config", "user.email", "t@t"}, {"config", "user.name", "t"},
		{"config", "commit.gpgsign", "false"}, {"commit", "-q", "--allow-empty", "-m", "x"},
	} {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	t.Chdir(dir)
	payload := t.TempDir()
	if err := os.WriteFile(filepath.Join(payload, "STEER.md"), []byte("steer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OMAKASE_PAYLOAD", payload)
	home := wireHome(t, hosts)
	xdg := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", xdg)
	stub := filepath.Join(xdg, "omakase", "bin", "current", "omakase")
	if err := os.MkdirAll(filepath.Dir(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return home
}

// A real `omakase init` wires the empty slot by default, and a re-init is
// the steady state: settings byte-identical, no second announcement.
func TestRunInitWiresStatuslineByDefault(t *testing.T) {
	home := initFixtureRepo(t, map[string]string{".claude": ""})
	var out, errB bytes.Buffer
	if code := run([]string{"omakase", "init"}, &out, &errB); code != 0 {
		t.Fatalf("init exit=%d stderr=%s", code, errB.String())
	}
	path := filepath.Join(home, ".claude", "settings.json")
	if _, ok := readJSON(t, path)["statusLine"]; !ok {
		t.Fatalf("init did not wire the statusline; stdout:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "statusLine") || !strings.Contains(out.String(), "written to") {
		t.Fatalf("wiring not announced in init output:\n%s", out.String())
	}
	// The same real init installs the user-level skills (#211) — this is
	// the wiring-level pin that the feature is actually called.
	if _, err := os.Stat(filepath.Join(home, ".claude", "skills", "omakase-init", "SKILL.md")); err != nil {
		t.Fatalf("init did not install the user-level skills: %v\nstdout:\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "agent skills installed") {
		t.Fatalf("skill install not announced:\n%s", out.String())
	}
	first, _ := os.ReadFile(path)

	out.Reset()
	errB.Reset()
	if code := run([]string{"omakase", "init"}, &out, &errB); code != 0 {
		t.Fatalf("re-init exit=%d stderr=%s", code, errB.String())
	}
	second, _ := os.ReadFile(path)
	if !bytes.Equal(first, second) {
		t.Fatalf("re-init churned the settings:\n%s", second)
	}
	if strings.Contains(out.String(), "written to") {
		t.Fatalf("re-init announced wiring again:\n%s", out.String())
	}
}

// `init --help` has zero side effects: even in a wireable repo it must not
// touch host settings.
func TestRunInitHelpNeverWires(t *testing.T) {
	home := initFixtureRepo(t, map[string]string{".claude": ""})
	var out, errB bytes.Buffer
	if code := run([]string{"omakase", "init", "--help"}, &out, &errB); code != 0 {
		t.Fatalf("exit=%d stderr=%s", code, errB.String())
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "settings.json")); !os.IsNotExist(err) {
		t.Fatal("init --help wired the statusline")
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "skills")); !os.IsNotExist(err) {
		t.Fatal("init --help installed user-level skills")
	}
}

// The nothing-remembered bare init (the newcomer first-run) installs
// nothing and must wire nothing.
func TestRunInitNothingRememberedNeverWires(t *testing.T) {
	home := initFixtureRepo(t, map[string]string{".claude": ""})
	t.Setenv("OMAKASE_PAYLOAD", "") // empty = unset for RunInit's precedence
	var out, errB bytes.Buffer
	if code := run([]string{"omakase", "init"}, &out, &errB); code != 0 {
		t.Fatalf("exit=%d stderr=%s", code, errB.String())
	}
	if !strings.Contains(out.String(), "nothing to refresh") {
		t.Fatalf("expected the first-run pointer, got:\n%s", out.String())
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "settings.json")); !os.IsNotExist(err) {
		t.Fatal("a nothing-remembered init wired the statusline")
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "skills")); !os.IsNotExist(err) {
		t.Fatal("a nothing-remembered init installed user-level skills")
	}
}

// wireCmd must survive the hosts' shells on every platform: forward
// slashes always (on Windows the settings command string reaches a shell,
// where backslashes are escapes), quotes only when the path has a space.
func TestWireCmdShellSafety(t *testing.T) {
	if got := wireCmd("/x/omakase"); got != "/x/omakase statusline" {
		t.Fatalf("plain path: %q", got)
	}
	if got := wireCmd("/Users/Eric Shen/.cache/omakase"); got != `"/Users/Eric Shen/.cache/omakase" statusline` {
		t.Fatalf("spaced path not quoted: %q", got)
	}
	// filepath.ToSlash converts only on Windows — on Unix a backslash is
	// a legal filename byte, so converting there would corrupt real paths.
	if runtime.GOOS == "windows" {
		if got := wireCmd(`C:\Users\e\.cache\omakase.exe`); got != "C:/Users/e/.cache/omakase.exe statusline" {
			t.Fatalf("backslashes not normalized: %q", got)
		}
	}
}

// stableWireBin normally mirrors the dispatchers' own path resolution; the
// passed home is the fallback for a machine where no home dir resolves, so
// the wire block never points at a bare relative path.
func TestStableWireBinFallsBackToPassedHome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("HOME is not the home-dir source on Windows")
	}
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("HOME", "")
	home := t.TempDir()
	want := filepath.Join(home, ".cache", "omakase", "bin", "current", "omakase")
	if got := stableWireBin(home); got != want {
		t.Fatalf("stableWireBin = %q, want %q", got, want)
	}
}

// The heal hook's command must run the stable binary's session-start hook
// and never fail the session, in the form the running host understands.
func TestHealHookEntry(t *testing.T) {
	e := healHookEntry()
	if e["type"] != "command" {
		t.Errorf("type = %v, want command", e["type"])
	}
	cmd, ok := e["command"].(string)
	if !ok || !strings.Contains(cmd, "hook session-start") {
		t.Fatalf("command = %v, want the session-start heal invocation", e["command"])
	}
	if !strings.Contains(cmd, "omakase/bin/current/omakase") {
		t.Errorf("command must exec the machine-wide binary copy:\n%s", cmd)
	}
	if runtime.GOOS == "windows" {
		// A SessionStart hook that exits non-zero is surfaced by the host
		// every session, so the PowerShell form restores the sh `|| true`
		// guarantee explicitly.
		if !strings.Contains(cmd, "exit 0") {
			t.Errorf("command must end in exit 0:\n%s", cmd)
		}
		if e["shell"] != "powershell" {
			t.Errorf("shell = %v, want powershell on Windows", e["shell"])
		}
	} else if _, has := e["shell"]; has {
		t.Errorf("shell key must be Windows-only, got %v", e["shell"])
	}
}
