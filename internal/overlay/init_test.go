package overlay

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Yuncun/omakase-harness/internal/fsx"
	"github.com/Yuncun/omakase-harness/internal/gitx"
	"github.com/Yuncun/omakase-harness/internal/hook"
	"github.com/Yuncun/omakase-harness/internal/state"
)

// RunInit integration tests. Path-bearing expectations are built from repo.OMK /
// repo.Root at test time rather than hardcoded, so assertions do not embed temp
// paths.
//
// Placement walk order is filepath.WalkDir's lexical order. Single-file (and
// single-top-dir) fixtures are order-invariant; the multi-file fixture
// (TestMultiFilePlacedTsv) asserts lexical order.
//
// Shared helpers writeFile / runGitT live in overlay_test.go.

// summaryTail is the fixed stdout block every successful init prints after its
// +/^/~/- lines.
const summaryTail = "omakase: ignores -> .git/info/exclude; new worktrees auto-install the harness. Nothing to commit.\n" +
	"omakase: see the whole harness any time with  omakase status\n" +
	"omakase: to customize, edit an injected file in place (omakase diff shows the change;\n" +
	"         keep or undo it via omakase status) — or fork the harness source and init from your copy.\n"

// verifiedLine is init's closing verdict — the three probes run fresh after
// the install. All-OK here, because init writes the dispatchers directly and
// plants the stable binary (initRepo) and just placed every file.
const verifiedLine = "omakase: verified — hooks installed ✓ · files present ✓ · files match ✓\n"

// steeringOnlyVerifiedLine is the same verdict for a harness whose manifest
// declares zero gates: no enforcement hooks were installed, so none are
// claimed (#149).
const steeringOnlyVerifiedLine = "omakase: verified — no gates declared · files present ✓ · files match ✓\n"

const gateContent = "#!/usr/bin/env bash\necho hi\n"

// uxStanzas is the wiring block every successful init appends after
// summaryTail. Currently empty: the status-bar wiring moved to the init
// verb in cmd/omakase (#123 item 5 — RunInit prints nothing about it), and
// worktree discipline is harness policy the binary never advertises (#172).
// Kept as the named slot so a future unconditional stanza has one place to
// land.
func uxStanzas() string {
	return ""
}

func sha256hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// chdir switches into dir for the duration of the test, restoring the original
// working directory on cleanup. Tests must not run in parallel (they share
// process cwd + env via t.Setenv).
func chdir(t *testing.T, dir string) {
	t.Helper()
	orig, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(orig) })
}

// initRepo builds an empty-committed git repo in a temp dir, chdirs into it,
// and returns the dir plus the discovered Repo (root/common/OMK) — the same
// discovery RunInit performs, so on-disk assertions use matching paths. It
// also isolates XDG_CACHE_HOME and plants an executable stable binary copy
// there (stubStableBin): init verifies the dispatchers' exec target and the
// closing verdict's hook proof checks it, so without one every init would
// warn and report NOT verified.
func initRepo(t *testing.T) (string, *state.Repo) {
	t.Helper()
	dir := t.TempDir()
	runGitT(t, dir, "init", "-q")
	runGitT(t, dir, "config", "user.email", "t@t")
	runGitT(t, dir, "config", "user.name", "t")
	runGitT(t, dir, "config", "commit.gpgsign", "false")
	runGitT(t, dir, "commit", "-q", "--allow-empty", "-m", "init")
	chdir(t, dir)
	stubStableBin(t)
	// A bare HOME (no host config dirs) keeps every init hermetic — nothing
	// under the developer's real home is ever read or written from tests.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir()) // Windows os.UserHomeDir
	repo, err := state.Discover(dir)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	return dir, repo
}

// stubStableBin points XDG_CACHE_HOME at a temp dir holding an executable
// file at hook.StableBinPath — the dispatchers' exec target.
func stubStableBin(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	plantStableBin(t)
}

// plantStableBin writes an executable file at hook.StableBinPath under the
// CURRENT environment — for tests that set their own XDG_CACHE_HOME.
func plantStableBin(t *testing.T) {
	t.Helper()
	stable := hook.StableBinPath()
	if err := os.MkdirAll(filepath.Dir(stable), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stable, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// singleGatePayload returns a payload dir shipping exactly one file,
// .omakase/gates/example.sh, and points OMAKASE_PAYLOAD at it.
func singleGatePayload(t *testing.T) string {
	t.Helper()
	p := t.TempDir()
	writeFile(t, filepath.Join(p, ".omakase", "gates", "example.sh"), gateContent)
	t.Setenv("OMAKASE_PAYLOAD", p)
	return p
}

func readFileT(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

func eq(t *testing.T, label, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s mismatch:\n got: %q\nwant: %q", label, got, want)
	}
}

// ---------------------------------------------------------------- fresh init

func TestFreshInit(t *testing.T) {
	dir, repo := initRepo(t)
	singleGatePayload(t)
	// Seed a known exclude so the whole-file assertion does not depend on git's
	// version-specific default template.
	writeFile(t, filepath.Join(repo.CommonDir, "info", "exclude"), "scratch/\n*.tmp\n")

	var stdout, stderr strings.Builder
	code := RunInit(nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%q", code, stderr.String())
	}

	wantOut := "omakase: placed 1 file(s), updated 0 to match the payload, skipped 0 committed path(s).\n" +
		"  + .omakase/gates/example.sh\n" + summaryTail + uxStanzas() + verifiedLine
	eq(t, "stdout", stdout.String(), wantOut)
	eq(t, "stderr", stderr.String(), "")

	// exclude = seeded lines + the derived block (single owned top dir + wiring),
	// every entry root-anchored with a leading "/" — an unanchored ".omakase/"
	// is a gitignore pattern that matches at any depth and would hide a
	// project's own "payload/.omakase" too.
	wantExclude := "scratch/\n*.tmp\n" +
		"# >>> omakase-harness >>>\n/.omakase/\n/.worktreeinclude\n# <<< omakase-harness <<<\n"
	eq(t, "exclude", readFileT(t, filepath.Join(repo.CommonDir, "info", "exclude")), wantExclude)

	// .worktreeinclude = same block minus .worktreeinclude itself, fresh file.
	wantWtinc := "# >>> omakase-harness >>>\n.omakase/\n# <<< omakase-harness <<<\n"
	eq(t, "wtinc", readFileT(t, filepath.Join(dir, ".worktreeinclude")), wantWtinc)

	// placed.tsv: one row (rel, kind, source label, sha256, 1).
	wantPlaced := ".omakase/gates/example.sh\t" + sha256hex([]byte(gateContent)) + "\n"
	eq(t, "placed.tsv", readFileT(t, filepath.Join(repo.OMK, "placed.tsv")), wantPlaced)

	// snapshot is a byte-equal, executable copy of the placed file.
	snap := filepath.Join(repo.OMK, "payload-snapshot", ".omakase", "gates", "example.sh")
	eq(t, "snapshot content", readFileT(t, snap), gateContent)
	if info, err := os.Stat(filepath.Join(dir, ".omakase", "gates", "example.sh")); err != nil ||
		(runtime.GOOS != "windows" && info.Mode().Perm()&0o100 == 0) {
		t.Errorf("placed .sh not executable: %v", err)
	}

	// the three dispatchers installed, byte-equal and executable (#98).
	for _, name := range hook.Names() {
		hf := filepath.Join(repo.CommonDir, "hooks", name)
		if !hook.Matches(hf, name) {
			t.Errorf("%s hook is not the omakase dispatcher", name)
		}
		if info, err := os.Stat(hf); err != nil ||
			(runtime.GOOS != "windows" && info.Mode().Perm()&0o100 == 0) {
			t.Errorf("%s hook not executable: %v", name, err)
		}
	}
	// zero committed footprint.
	if out := gitx.OutOr(repo.Root, "status", "--porcelain"); out != "" {
		t.Errorf("git status not clean: %q", out)
	}
}

// init writes the permanent dispatchers directly (no runner to provision):
// each gate hook is byte-equal to what hook.Dispatcher produces.
func TestInitWritesDispatchers(t *testing.T) {
	_, repo := initRepo(t)
	singleGatePayload(t)

	var out, errb strings.Builder
	if code := RunInit(nil, &out, &errb); code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%q", code, errb.String())
	}
	for _, name := range hook.Names() {
		if !hook.Matches(filepath.Join(repo.CommonDir, "hooks", name), name) {
			t.Errorf("%s dispatcher missing after init", name)
		}
	}
}

// ---------------------------------------------------- opt-in wiring (#149)

// steeringOnlyPayload returns a payload whose manifest declares zero gates
// (instructions only) and points OMAKASE_PAYLOAD at it.
func steeringOnlyPayload(t *testing.T) string {
	t.Helper()
	p := t.TempDir()
	writeFile(t, filepath.Join(p, "omakase.manifest"), "name: steer-only\n")
	writeFile(t, filepath.Join(p, "CLAUDE.md"), "# rules\n")
	t.Setenv("OMAKASE_PAYLOAD", p)
	return p
}

// A zero-gate manifest gets no enforcement dispatchers — only the heal hook
// — and says so.
func TestSteeringOnlyInitHooks(t *testing.T) {
	_, repo := initRepo(t)
	steeringOnlyPayload(t)

	var out, errb strings.Builder
	if code := RunInit(nil, &out, &errb); code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%q", code, errb.String())
	}
	for _, name := range []string{"pre-commit", "pre-push"} {
		if _, err := os.Stat(filepath.Join(repo.CommonDir, "hooks", name)); !os.IsNotExist(err) {
			t.Errorf("%s hook written for a zero-gate harness (err=%v)", name, err)
		}
	}
	if !hook.Matches(filepath.Join(repo.CommonDir, "hooks", "post-checkout"), "post-checkout") {
		t.Error("post-checkout heal hook missing (clean repo keeps it)")
	}
	if !strings.Contains(out.String(), "omakase: no gates declared — nothing blocks commits or pushes here.\n") {
		t.Errorf("missing opt-in-wiring notice:\n%s", out.String())
	}
	if !strings.Contains(out.String(), steeringOnlyVerifiedLine) {
		t.Errorf("verdict should not claim hooks:\n%s", out.String())
	}
}

// With the machine-wide binary missing, a steering-only install must not
// warn that commits will be blocked: no gate hook was written and the heal
// hook fails open, so nothing blocks. (A gated install does warn — the
// warning's whole point.)
func TestSteeringOnlyNoBlockedCommitsWarning(t *testing.T) {
	_, _ = initRepo(t)
	steeringOnlyPayload(t)
	if err := os.Remove(hook.StableBinPath()); err != nil {
		t.Fatal(err)
	}

	var out, errb strings.Builder
	if code := RunInit(nil, &out, &errb); code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%q", code, errb.String())
	}
	if strings.Contains(errb.String(), "commits will be blocked") {
		t.Errorf("blocked-commits warning printed for a heal-only install:\n%s", errb.String())
	}
}

// A zero-gate harness has nothing to conflict over: an incumbent hook stops
// the refusal from firing, is left byte-identical, and the heal hook is
// skipped with the degrade printed.
func TestSteeringOnlyInitWithIncumbent(t *testing.T) {
	_, repo := initRepo(t)
	steeringOnlyPayload(t)
	incumbent := "#!/bin/sh\nexit 0\n"
	writeFile(t, filepath.Join(repo.CommonDir, "hooks", "pre-commit"), incumbent)

	var out, errb strings.Builder
	if code := RunInit(nil, &out, &errb); code != 0 {
		t.Fatalf("exit = %d, want 0 (no refusal for zero gates); stderr=%q", code, errb.String())
	}
	if got := readFileT(t, filepath.Join(repo.CommonDir, "hooks", "pre-commit")); got != incumbent {
		t.Errorf("incumbent pre-commit was touched: %q", got)
	}
	for _, name := range []string{"pre-push", "post-checkout"} {
		if _, err := os.Stat(filepath.Join(repo.CommonDir, "hooks", name)); !os.IsNotExist(err) {
			t.Errorf("%s hook written despite incumbent (err=%v)", name, err)
		}
	}
	if !strings.Contains(out.String(), "omakase: ignores -> .git/info/exclude. Nothing to commit.\n") {
		t.Errorf("worktree auto-install claimed without a heal hook:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "omakase: existing git hooks left untouched; without the heal hook, run a bare\n") {
		t.Errorf("missing heal-degrade notice:\n%s", out.String())
	}
	// Placement itself proceeded normally.
	if !strings.Contains(out.String(), "  + CLAUDE.md\n") {
		t.Errorf("steering file not placed:\n%s", out.String())
	}
}

// Re-init after a harness drops its last gate deletes omakase's own
// enforcement dispatchers (never a foreign hook) and keeps the heal hook.
func TestSteeringOnlyReinitRemovesDispatchers(t *testing.T) {
	_, repo := initRepo(t)
	p := t.TempDir()
	t.Setenv("OMAKASE_PAYLOAD", p)
	writeFile(t, filepath.Join(p, "omakase.manifest"),
		"name: shrinker\n\ngate: g\n  hook: pre-commit\n  run: .omakase/gates/g.sh\n")
	writeFile(t, filepath.Join(p, ".omakase", "gates", "g.sh"), gateContent)
	if err := os.Chmod(filepath.Join(p, ".omakase", "gates", "g.sh"), 0o755); err != nil {
		t.Fatal(err)
	}

	var o1, e1 strings.Builder
	if code := RunInit(nil, &o1, &e1); code != 0 {
		t.Fatalf("gated init exit = %d; stderr=%q", code, e1.String())
	}
	for _, name := range hook.Names() {
		if !hook.Matches(filepath.Join(repo.CommonDir, "hooks", name), name) {
			t.Fatalf("%s dispatcher missing after gated init", name)
		}
	}

	writeFile(t, filepath.Join(p, "omakase.manifest"), "name: shrinker\n")
	var o2, e2 strings.Builder
	if code := RunInit(nil, &o2, &e2); code != 0 {
		t.Fatalf("gateless re-init exit = %d; stderr=%q", code, e2.String())
	}
	for _, name := range []string{"pre-commit", "pre-push"} {
		if _, err := os.Stat(filepath.Join(repo.CommonDir, "hooks", name)); !os.IsNotExist(err) {
			t.Errorf("%s dispatcher survived the drop to zero gates (err=%v)", name, err)
		}
	}
	if !hook.Matches(filepath.Join(repo.CommonDir, "hooks", "post-checkout"), "post-checkout") {
		t.Error("post-checkout heal hook lost on gateless re-init")
	}
}

// ---------------------------------------------------------------- idempotency

func TestIdempotentRerun(t *testing.T) {
	_, repo := initRepo(t)
	singleGatePayload(t)

	var o1, e1 strings.Builder
	if code := RunInit(nil, &o1, &e1); code != 0 {
		t.Fatalf("first init exit = %d", code)
	}
	excludeAfter1 := readFileT(t, filepath.Join(repo.CommonDir, "info", "exclude"))
	placedAfter1 := readFileT(t, filepath.Join(repo.OMK, "placed.tsv"))

	var o2, e2 strings.Builder
	if code := RunInit(nil, &o2, &e2); code != 0 {
		t.Fatalf("second init exit = %d", code)
	}
	// Second run: identical stdout, no stderr, and state unchanged (one block).
	eq(t, "rerun stdout", o2.String(), o1.String())
	eq(t, "rerun stderr", e2.String(), "")
	eq(t, "exclude unchanged", readFileT(t, filepath.Join(repo.CommonDir, "info", "exclude")), excludeAfter1)
	eq(t, "placed.tsv unchanged", readFileT(t, filepath.Join(repo.OMK, "placed.tsv")), placedAfter1)
}

// ---------------------------------------------------------------- tracked skip

func TestTrackedSkip(t *testing.T) {
	dir, _ := initRepo(t)
	p := singleGatePayload(t)
	writeFile(t, filepath.Join(p, "AGENTS.md"), "payload agents\n")
	// repo commits its own AGENTS.md (a payload path).
	writeFile(t, filepath.Join(dir, "AGENTS.md"), "COMMITTED agents\n")
	runGitT(t, dir, "add", "AGENTS.md")
	runGitT(t, dir, "commit", "-q", "-m", "team")

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%q", code, stderr.String())
	}
	// WalkDir lexical order: .omakase before AGENTS.md, so example.sh is placed
	// (the sole + line) and AGENTS.md is skipped (the sole ~ line).
	wantOut := "omakase: placed 1 file(s), updated 0 to match the payload, skipped 1 committed path(s).\n" +
		"  + .omakase/gates/example.sh\n" +
		fmt.Sprintf(msgRowSkippedCommitted, "AGENTS.md") +
		summaryTail + uxStanzas() + verifiedLine
	eq(t, "stdout", stdout.String(), wantOut)
	eq(t, "stderr", stderr.String(), "omakase: SKIP (already tracked) AGENTS.md\n")
	// committed file left untouched.
	eq(t, "committed AGENTS.md", readFileT(t, filepath.Join(dir, "AGENTS.md")), "COMMITTED agents\n")
}

// ---------------------------------------------------------------- overwrite

func TestMachineryDriftHealedOnReinit(t *testing.T) {
	dir, _ := initRepo(t)
	singleGatePayload(t)

	var o1, e1 strings.Builder
	if code := RunInit(nil, &o1, &e1); code != 0 {
		t.Fatalf("first init exit = %d", code)
	}
	// A drifted machinery file (the ledgered gate) is torn state, not a user
	// edit: re-init heals it to canonical, with no backup tree.
	writeFile(t, filepath.Join(dir, ".omakase", "gates", "example.sh"), "MY EDIT\n")

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("re-init exit = %d; stderr=%q", code, stderr.String())
	}
	eq(t, "stderr", stderr.String(), "omakase: updated .omakase/gates/example.sh to match the payload\n")
	// summary carries the ^ line.
	if !strings.Contains(stdout.String(), "  ^ updated to match the payload: .omakase/gates/example.sh\n") {
		t.Errorf("stdout missing ^ line:\n%s", stdout.String())
	}
	if !strings.HasPrefix(stdout.String(), "omakase: placed 1 file(s), updated 1 to match the payload, skipped 0 committed path(s).\n") {
		t.Errorf("stdout summary count wrong:\n%s", stdout.String())
	}
	eq(t, "gate restored", readFileT(t, filepath.Join(dir, ".omakase", "gates", "example.sh")), gateContent)
}

// TestFirstInstallRefusesUserFile: with no prior ledger, a user's own
// untracked file at a payload path is not omakase's to replace — init refuses
// whole, names the file, and changes nothing (the Stow rule).
func TestFirstInstallRefusesUserFile(t *testing.T) {
	dir, _ := initRepo(t)
	singleGatePayload(t)
	writeFile(t, filepath.Join(dir, ".omakase", "gates", "example.sh"), "MY OWN FILE\n")

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 1 {
		t.Fatalf("exit = %d, want 1 (refusal); stderr=%q", code, stderr.String())
	}
	eq(t, "file untouched", readFileT(t, filepath.Join(dir, ".omakase", "gates", "example.sh")), "MY OWN FILE\n")
	if !strings.Contains(stderr.String(), "REFUSING init") || !strings.Contains(stderr.String(), ".omakase/gates/example.sh — already exists and was not placed by omakase") {
		t.Errorf("stderr missing refusal naming the file: %q", stderr.String())
	}
}

// ---------------------------------------------------------------- orphan sweep

func TestSweepDeletesUnchangedOrphan(t *testing.T) {
	dir, _ := initRepo(t)
	p := singleGatePayload(t)
	extra := filepath.Join(p, ".omakase", "gates", "extra.sh")
	writeFile(t, extra, "#!/bin/sh\necho extra\n")

	var o1, e1 strings.Builder
	if code := RunInit(nil, &o1, &e1); code != 0 {
		t.Fatalf("first init exit = %d", code)
	}
	// Payload shrinks: extra.sh dropped between versions.
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("re-init exit = %d; stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "  - removed (placed by a prior init, no longer in the payload): .omakase/gates/extra.sh\n") {
		t.Errorf("stdout missing sweep - line:\n%s", stdout.String())
	}
	eq(t, "sweep stderr", stderr.String(), "")
	if _, err := os.Lstat(filepath.Join(dir, ".omakase", "gates", "extra.sh")); !os.IsNotExist(err) {
		t.Errorf("orphan not swept")
	}
}

func TestSweepWarnsEditedOrphan(t *testing.T) {
	dir, _ := initRepo(t)
	p := singleGatePayload(t)
	extra := filepath.Join(p, ".omakase", "gates", "extra.sh")
	writeFile(t, extra, "#!/bin/sh\necho extra\n")

	var o1, e1 strings.Builder
	if code := RunInit(nil, &o1, &e1); code != 0 {
		t.Fatalf("first init exit = %d", code)
	}
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}
	// User edited the orphan: init must not destroy it — warn and keep.
	writeFile(t, filepath.Join(dir, ".omakase", "gates", "extra.sh"), "LOCAL EDIT\n")

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("re-init exit = %d", code)
	}
	wantWarn := fmt.Sprintf(msgStaleEditedLeft, ".omakase/gates/extra.sh")
	eq(t, "sweep warn stderr", stderr.String(), wantWarn)
	// The edited orphan survives untouched, and is not reported as swept.
	eq(t, "orphan kept", readFileT(t, filepath.Join(dir, ".omakase", "gates", "extra.sh")), "LOCAL EDIT\n")
	if strings.Contains(stdout.String(), "extra.sh") {
		t.Errorf("edited orphan wrongly listed in summary:\n%s", stdout.String())
	}
}

// ---------------------------------------------------------------- cut-over

func TestCutoverRefusalWithoutConfirm(t *testing.T) {
	dir, _ := initRepo(t)
	p := singleGatePayload(t)
	writeFile(t, filepath.Join(p, "AGENTS.md"), "payload agents\n")
	writeFile(t, filepath.Join(dir, "AGENTS.md"), "COMMITTED\n")
	runGitT(t, dir, "add", "AGENTS.md")
	runGitT(t, dir, "commit", "-q", "-m", "team")
	t.Setenv("OMAKASE_CUTOVER_CONFIRM", "")

	var stdout, stderr strings.Builder
	code := RunInit([]string{"--cut-over"}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	wantOut := "omakase: cut-over will run  git rm --cached  on 1 tracked file(s):\n" +
		"    AGENTS.md\n" +
		"  This STAGES A DELETION of each shared file. The next commit — including an agent\n" +
		"  auto-commit — applies that deletion FOR EVERYONE who pulls it, and upstream changes\n" +
		"  to these files will then produce modify/delete conflicts. The files stay on disk;\n" +
		"  the injected (gitignored) copies take over locally. Undo before committing with\n" +
		"  'git restore --staged <file>'; 'git add <file>' re-tracks later.\n"
	eq(t, "cutover plan stdout", stdout.String(), wantOut)
	eq(t, "cutover refusal stderr", stderr.String(),
		"omakase: REFUSING cut-over without confirmation. Re-run with OMAKASE_CUTOVER_CONFIRM=1 to proceed. Nothing was changed.\n")
	// nothing mutated: file still tracked, nothing staged, lefthook never ran.
	if !gitTracked(dir, "AGENTS.md") {
		t.Error("AGENTS.md untracked after a refusal")
	}
	if out := gitx.OutOr(dir, "status", "--porcelain"); out != "" {
		t.Errorf("refusal left changes: %q", out)
	}
}

func TestCutoverConfirmed(t *testing.T) {
	dir, _ := initRepo(t)
	p := singleGatePayload(t)
	writeFile(t, filepath.Join(p, "AGENTS.md"), "payload agents\n")
	writeFile(t, filepath.Join(dir, "AGENTS.md"), "COMMITTED\n")
	runGitT(t, dir, "add", "AGENTS.md")
	runGitT(t, dir, "commit", "-q", "-m", "team")
	t.Setenv("OMAKASE_CUTOVER_CONFIRM", "1")

	var stdout, stderr strings.Builder
	if code := RunInit([]string{"--cut-over"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "omakase: cut-over staged 1 deletion(s) — review with 'git status' and commit them yourself.\n") {
		t.Errorf("stdout missing staged confirmation:\n%s", stdout.String())
	}
	// AGENTS.md untracked, deletion staged, injected copy took over on disk.
	if gitTracked(dir, "AGENTS.md") {
		t.Error("AGENTS.md still tracked after confirmed cut-over")
	}
	if out := gitx.OutOr(dir, "status", "--porcelain"); !strings.Contains(out, "D  AGENTS.md") {
		t.Errorf("no staged deletion: %q", out)
	}
	eq(t, "injected copy on disk", readFileT(t, filepath.Join(dir, "AGENTS.md")), "payload agents\n")
}

func TestCutoverNothingTracked(t *testing.T) {
	initRepo(t)
	singleGatePayload(t)

	var stdout, stderr strings.Builder
	if code := RunInit([]string{"--cut-over"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if !strings.HasPrefix(stdout.String(), "omakase: --cut-over: no payload path is tracked by this repo — nothing to cut over.\n") {
		t.Errorf("stdout missing nothing-to-cut-over line:\n%s", stdout.String())
	}
}

// ---------------------------------------------------------- collision guard

func TestCollisionWarning(t *testing.T) {
	dir, repo := initRepo(t)
	singleGatePayload(t)

	var o1, e1 strings.Builder
	if code := RunInit(nil, &o1, &e1); code != 0 {
		t.Fatalf("first init exit = %d", code)
	}
	// Simulate an upstream commit landing a tracked file at the placed path.
	writeFile(t, filepath.Join(dir, ".omakase", "gates", "example.sh"), "UPSTREAM\n")
	runGitT(t, dir, "add", "-f", ".omakase/gates/example.sh")
	runGitT(t, dir, "commit", "-q", "-m", "upstream")

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("re-init exit = %d; stderr=%q", code, stderr.String())
	}
	wantWarn := fmt.Sprintf(msgInitTrackedCollision, ".omakase/gates/example.sh", ".omakase/gates/example.sh")
	if !strings.Contains(stderr.String(), wantWarn) {
		t.Errorf("collision warning bytes mismatch:\n got: %q\nwant substr: %q", stderr.String(), wantWarn)
	}
	// tracked file left untouched; no backup tree is written (the harness
	// version is reproducible from the source).
	eq(t, "tracked file untouched", readFileT(t, filepath.Join(dir, ".omakase", "gates", "example.sh")), "UPSTREAM\n")
	if _, err := os.Stat(filepath.Join(repo.OMK, "clobbered")); !os.IsNotExist(err) {
		t.Errorf("clobbered/ backup tree written (err=%v); it was retired", err)
	}
}

// ---------------------------------------------------------- incumbent guards

// assertIncumbentRefusal runs init and asserts exit 1 with a stderr containing
// the incumbent header + a substring, and that nothing was placed.
func assertIncumbentRefusal(t *testing.T, dir string, stderr string, code int, mustContain string) {
	t.Helper()
	if code != 1 {
		t.Fatalf("exit = %d, want 1; stderr=%q", code, stderr)
	}
	if !strings.HasPrefix(stderr, "omakase: REFUSING to install — an incumbent hook manager is present:\n") {
		t.Errorf("stderr missing refusal header:\n%s", stderr)
	}
	if !strings.Contains(stderr, mustContain) {
		t.Errorf("stderr missing %q:\n%s", mustContain, stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, ".omakase")); err == nil {
		t.Error("placed files despite refusal")
	}
}

func TestIncumbentHuskyDir(t *testing.T) {
	dir, _ := initRepo(t)
	singleGatePayload(t)
	if err := os.MkdirAll(filepath.Join(dir, ".husky"), 0o755); err != nil {
		t.Fatal(err)
	}
	var out, errb strings.Builder
	code := RunInit(nil, &out, &errb)
	assertIncumbentRefusal(t, dir, errb.String(), code, "  - .husky/ directory (husky)\n")
}

func TestIncumbentTrackedHusky(t *testing.T) {
	dir, _ := initRepo(t)
	// payload also ships .husky: a git-tracked .husky still refuses (the exemption
	// is for untracked payload-matching content only).
	p := singleGatePayload(t)
	writeFile(t, filepath.Join(p, ".husky", "pre-commit"), "#!/bin/sh\ntrue\n")
	writeFile(t, filepath.Join(dir, ".husky", "pre-commit"), "#!/bin/sh\nnpx jest\n")
	runGitT(t, dir, "add", ".husky")
	runGitT(t, dir, "commit", "-q", "-m", "husky")

	var out, errb strings.Builder
	code := RunInit(nil, &out, &errb)
	assertIncumbentRefusal(t, dir, errb.String(), code, "  - .husky/ content is git-tracked (the project's own husky setup)\n")
}

func TestIncumbentPrepareScript(t *testing.T) {
	dir, _ := initRepo(t)
	singleGatePayload(t)
	writeFile(t, filepath.Join(dir, "package.json"), "{ \"scripts\": { \"prepare\": \"husky\" } }\n")

	var out, errb strings.Builder
	code := RunInit(nil, &out, &errb)
	assertIncumbentRefusal(t, dir, errb.String(), code,
		"  - package.json \"prepare\" script wires a hook manager (husky / simple-git-hooks) — npm install would overwrite omakase's hooks\n")
}

func TestIncumbentForeignHook(t *testing.T) {
	dir, repo := initRepo(t)
	singleGatePayload(t)
	hook := filepath.Join(repo.CommonDir, "hooks", "pre-push")
	writeFile(t, hook, "#!/bin/sh\necho team-gate\nexit 1\n")
	if err := os.Chmod(hook, 0o755); err != nil {
		t.Fatal(err)
	}
	var out, errb strings.Builder
	code := RunInit(nil, &out, &errb)
	assertIncumbentRefusal(t, dir, errb.String(), code,
		"  - pre-push: existing hook in "+filepath.Join(repo.CommonDir, "hooks")+"\n")
	// the foreign hook is left exactly in place (not displaced).
	eq(t, "foreign hook untouched", readFileT(t, hook), "#!/bin/sh\necho team-gate\nexit 1\n")
}

func TestIncumbentPrecommitStub(t *testing.T) {
	dir, repo := initRepo(t)
	singleGatePayload(t)
	writeFile(t, filepath.Join(dir, ".pre-commit-config.yaml"), "repos: []\n")
	hook := filepath.Join(repo.CommonDir, "hooks", "pre-commit")
	writeFile(t, hook, "#!/usr/bin/env bash\n# File generated by pre-commit: https://pre-commit.com\nexit 0\n")
	if err := os.Chmod(hook, 0o755); err != nil {
		t.Fatal(err)
	}
	var out, errb strings.Builder
	code := RunInit(nil, &out, &errb)
	assertIncumbentRefusal(t, dir, errb.String(), code,
		"  - pre-commit: installed pre-commit-framework stub (plus .pre-commit-config.yaml)\n")
}

func TestIncumbentForeignHooksPath(t *testing.T) {
	dir, _ := initRepo(t)
	singleGatePayload(t)
	runGitT(t, dir, "config", "core.hooksPath", ".husky/_")

	var out, errb strings.Builder
	code := RunInit(nil, &out, &errb)
	assertIncumbentRefusal(t, dir, errb.String(), code,
		"  - core.hooksPath = '.husky/_' (a foreign hook manager owns the hooks dir; husky v9 sets .husky/_)\n")
}

// TestRedundantHooksPathCleared: core.hooksPath pointing at the repo's own hooks
// dir is redundant, not foreign — init clears it (with a stdout notice) and
// succeeds.
func TestRedundantHooksPathCleared(t *testing.T) {
	dir, _ := initRepo(t)
	singleGatePayload(t)
	runGitT(t, dir, "config", "core.hooksPath", ".git/hooks")

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "omakase: cleared redundant core.hooksPath (it named the repo's own hooks dir; the effective hooks dir is unchanged).\n") {
		t.Errorf("stdout missing cleared-hooksPath notice:\n%s", stdout.String())
	}
	if v := gitx.OutOr(dir, "config", "--get", "core.hooksPath"); v != "" {
		t.Errorf("core.hooksPath still set: %q", v)
	}
}

// TestStockLFSAccepted: the four stock `git lfs install` hooks are absorbed by
// lefthook, not treated as a rival manager — init installs cleanly.
func TestStockLFSAccepted(t *testing.T) {
	dir, repo := initRepo(t)
	singleGatePayload(t)
	for _, h := range []string{"post-checkout", "post-commit", "post-merge", "pre-push"} {
		hf := filepath.Join(repo.CommonDir, "hooks", h)
		writeFile(t, hf, "#!/bin/sh\ncommand -v git-lfs >/dev/null 2>&1 || { printf >&2 \"%s\" \"no git-lfs\"; exit 2; }\ngit lfs "+h+" \"$@\"\n")
		if err := os.Chmod(hf, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var out, errb strings.Builder
	if code := RunInit(nil, &out, &errb); code != 0 {
		t.Fatalf("exit = %d, want 0 (LFS repo should install); stderr=%q", code, errb.String())
	}
	if _, err := os.Stat(filepath.Join(dir, ".omakase", "gates", "example.sh")); err != nil {
		t.Errorf("gate not placed in an LFS repo: %v", err)
	}
	// The displacement is announced (#190): silence read as "my LFS hook got
	// clobbered". Only the hooks omakase writes are named — post-commit and
	// post-merge stubs stay in place untouched.
	for _, want := range []string{"git-lfs pre-push hook", "git-lfs post-checkout hook"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("init output missing the %s displacement notice:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "post-merge") {
		t.Errorf("init claims to displace post-merge, which it does not write:\n%s", out.String())
	}
	// A re-init is quiet on the subject: the stubs are dispatchers now.
	out.Reset()
	if code := RunInit(nil, &out, &errb); code != 0 {
		t.Fatalf("re-init exit = %d; stderr=%q", code, errb.String())
	}
	if strings.Contains(out.String(), "git-lfs") {
		t.Errorf("re-init repeats the displacement notice:\n%s", out.String())
	}
}

// TestForeignHookAlongsideLFS: a genuine foreign hook next to LFS hooks refuses
// and names only it, never an exempt LFS event.
func TestForeignHookAlongsideLFS(t *testing.T) {
	dir, repo := initRepo(t)
	singleGatePayload(t)
	for _, h := range []string{"post-checkout", "post-commit", "post-merge", "pre-push"} {
		hf := filepath.Join(repo.CommonDir, "hooks", h)
		writeFile(t, hf, "#!/bin/sh\ncommand -v git-lfs >/dev/null 2>&1 || exit 2\ngit lfs "+h+" \"$@\"\n")
		if err := os.Chmod(hf, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	foreign := filepath.Join(repo.CommonDir, "hooks", "pre-commit")
	writeFile(t, foreign, "#!/bin/sh\necho team-precommit\nexit 1\n")
	if err := os.Chmod(foreign, 0o755); err != nil {
		t.Fatal(err)
	}
	var out, errb strings.Builder
	code := RunInit(nil, &out, &errb)
	assertIncumbentRefusal(t, dir, errb.String(), code, "  - pre-commit: existing hook in ")
	for _, exempt := range []string{"post-checkout", "post-commit", "post-merge", "pre-push"} {
		if strings.Contains(errb.String(), "  - "+exempt+":") {
			t.Errorf("refusal wrongly named exempt LFS hook %q:\n%s", exempt, errb.String())
		}
	}
}

// ---------------------------------------------------------------- manifest guard

// A payload that still ships lefthook-local.yml is from before the gate module;
// init refuses with migration instructions and places nothing.
func TestLefthookLocalRefusal(t *testing.T) {
	dir, _ := initRepo(t)
	p := singleGatePayload(t)
	writeFile(t, filepath.Join(p, "lefthook-local.yml"),
		"pre-commit:\n  jobs:\n    - name: x\n      run: bash .omakase/gates/example.sh\n")

	var stdout, stderr strings.Builder
	code := RunInit(nil, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "lefthook-local.yml, which omakase no longer reads") ||
		!strings.Contains(stderr.String(), "gate: blocks in omakase.manifest") {
		t.Errorf("stderr = %q, want the migration message", stderr.String())
	}
	eq(t, "refusal stdout", stdout.String(), "")
	if _, err := os.Stat(filepath.Join(dir, ".omakase")); err == nil {
		t.Error("placed files despite the refusal")
	}
}

// The "nothing runs undeclared" check moved to the manifest: a gate whose run:
// names a payload script the harness does not ship refuses the whole harness.
func TestManifestMissingRunScriptRefusal(t *testing.T) {
	dir, _ := initRepo(t)
	p := singleGatePayload(t)
	writeFile(t, filepath.Join(p, "omakase.manifest"),
		"name: h\nversion: 1\n\ngate: x\n  hook: pre-commit\n  run: .omakase/gates/missing.sh\n")

	var stdout, stderr strings.Builder
	code := RunInit(nil, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "does not ship") || !strings.Contains(stderr.String(), "Nothing was changed") {
		t.Errorf("stderr = %q, want the missing-script refusal", stderr.String())
	}
	if _, err := os.Stat(filepath.Join(dir, ".omakase")); err == nil {
		t.Error("placed files despite the refusal")
	}
}

// A malformed gate block (unknown key, bad hook, duplicate name) refuses the
// whole harness before placing anything.
func TestManifestBadGateRefusal(t *testing.T) {
	dir, _ := initRepo(t)
	p := singleGatePayload(t)
	writeFile(t, filepath.Join(p, "omakase.manifest"),
		"name: h\nversion: 1\n\ngate: x\n  hook: post-merge\n  run: true\n")

	var stdout, stderr strings.Builder
	code := RunInit(nil, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "invalid declaration") {
		t.Errorf("stderr = %q, want the invalid-declaration refusal", stderr.String())
	}
	if _, err := os.Stat(filepath.Join(dir, ".omakase")); err == nil {
		t.Error("placed files despite the refusal")
	}
}

// A manifest advisory block (#218) is validated like a gate block: a malformed
// one refuses the whole harness, and a run: naming an unshipped payload script
// refuses too.
func TestManifestBadAdvisoryRefusal(t *testing.T) {
	dir, _ := initRepo(t)
	p := singleGatePayload(t)
	writeFile(t, filepath.Join(p, "omakase.manifest"),
		"name: h\nversion: 1\n\nadvisory: a\n  purpose: no run key\n")

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "missing required key run") {
		t.Errorf("stderr = %q, want the missing-run refusal", stderr.String())
	}
	if _, err := os.Stat(filepath.Join(dir, ".omakase")); err == nil {
		t.Error("placed files despite the refusal")
	}
}

func TestManifestAdvisoryMissingScriptRefusal(t *testing.T) {
	dir, _ := initRepo(t)
	p := singleGatePayload(t)
	writeFile(t, filepath.Join(p, "omakase.manifest"),
		"name: h\nversion: 1\n\nadvisory: a\n  run: .omakase/advisories/missing.sh\n")

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "does not ship") {
		t.Errorf("stderr = %q, want the missing-script refusal", stderr.String())
	}
	if _, err := os.Stat(filepath.Join(dir, ".omakase")); err == nil {
		t.Error("placed files despite the refusal")
	}
}

// Init names the advisories it wired — code that will run at every session
// start must be visible at consent time (#218).
func TestInitAdvisoryConsentLine(t *testing.T) {
	initRepo(t)
	p := singleGatePayload(t)
	writeFile(t, filepath.Join(p, "omakase.manifest"),
		"name: h\nversion: 1\n\nadvisory: branch-freshness\n  run: echo behind\nadvisory: detached-head\n  run: echo detached\n")

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "branch-freshness, detached-head") {
		t.Errorf("stdout = %q, want the advisory consent line naming both checks", stdout.String())
	}
}

// ---------------------------------------------------------------- rotation

func TestLedgerRotation(t *testing.T) {
	_, repo := initRepo(t)
	singleGatePayload(t)
	// Seed a pre-v2 6-column ledger row.
	if err := os.MkdirAll(repo.OMK, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(repo.OMK, "ledger.tsv"), "111\thook\tgate\tpass\t5\tdeadbeef\n")

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%q", code, stderr.String())
	}
	// The rotation is silent (#49 case 2): an internal store-format migration
	// is not surfaced to the user.
	if strings.Contains(stdout.String(), "rotated a pre-v2") {
		t.Errorf("rotation notice leaked to stdout:\n%s", stdout.String())
	}
	if _, err := os.Stat(filepath.Join(repo.OMK, "ledger.tsv.pre-v2.bak")); err != nil {
		t.Errorf("ledger not rotated aside: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo.OMK, "ledger.tsv")); !os.IsNotExist(err) {
		t.Errorf("original ledger.tsv still present after rotation")
	}
}

// A 4-column (post-v2) ledger must not rotate. Rotation triggers only at 6+
// columns, so the boundary is pinned on both the common post-v2 case (4 columns,
// this test) and the one-short-of-trigger case (5 columns,
// TestLedgerNoRotationFor5Columns).
func TestLedgerNoRotationFor4Columns(t *testing.T) {
	_, repo := initRepo(t)
	singleGatePayload(t)
	if err := os.MkdirAll(repo.OMK, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(repo.OMK, "ledger.tsv"), "111\tname\tpass\tdeadbeefdeadbeef\n")

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if strings.Contains(stdout.String(), "rotated a pre-v2") {
		t.Errorf("rotated a non-6-column ledger:\n%s", stdout.String())
	}
	if _, err := os.Stat(filepath.Join(repo.OMK, "ledger.tsv.pre-v2.bak")); err == nil {
		t.Error("created a .pre-v2.bak for a 4-column ledger")
	}
}

// A genuine 5-column ledger row (one column short of the 6-column rotation
// trigger) must also not rotate — pins the boundary from the other side.
func TestLedgerNoRotationFor5Columns(t *testing.T) {
	_, repo := initRepo(t)
	singleGatePayload(t)
	if err := os.MkdirAll(repo.OMK, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(repo.OMK, "ledger.tsv"), "111\tname\tpass\tdeadbeefdeadbeef\textra\n")

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if strings.Contains(stdout.String(), "rotated a pre-v2") {
		t.Errorf("rotated a non-6-column ledger:\n%s", stdout.String())
	}
	if _, err := os.Stat(filepath.Join(repo.OMK, "ledger.tsv.pre-v2.bak")); err == nil {
		t.Error("created a .pre-v2.bak for a 5-column ledger")
	}
}

// TestLedgerRotationFailureContinues: when the rotate-aside rename fails (here,
// constructed portably by pre-creating ledger.tsv.pre-v2.bak as a directory, so
// os.Rename onto it fails on both macOS and Linux), the failure prints no notice
// and does not abort the run: placement completes, and the pre-v2 ledger is left
// exactly where it was because the rename never happened.
func TestLedgerRotationFailureContinues(t *testing.T) {
	dir, repo := initRepo(t)
	singleGatePayload(t)
	if err := os.MkdirAll(repo.OMK, 0o755); err != nil {
		t.Fatal(err)
	}
	const ledgerContent = "111\thook\tgate\tpass\t5\tdeadbeef\n" // 6 columns: triggers rotation
	writeFile(t, filepath.Join(repo.OMK, "ledger.tsv"), ledgerContent)
	// The rotation destination already exists as a directory: os.Rename onto it fails.
	if err := os.MkdirAll(filepath.Join(repo.OMK, "ledger.tsv.pre-v2.bak"), 0o755); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr strings.Builder
	code := RunInit(nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, want 0 (a failed rotate must not abort the run); stderr=%q", code, stderr.String())
	}
	if strings.Contains(stdout.String(), "rotated a pre-v2") {
		t.Errorf("printed the rotation notice despite a failed rename:\n%s", stdout.String())
	}
	// The original ledger is untouched (the rename never happened) ...
	eq(t, "ledger.tsv left in place", readFileT(t, filepath.Join(repo.OMK, "ledger.tsv")), ledgerContent)
	// ... and the pre-existing directory at the rotation destination is untouched.
	if info, err := os.Stat(filepath.Join(repo.OMK, "ledger.tsv.pre-v2.bak")); err != nil || !info.IsDir() {
		t.Errorf(".pre-v2.bak directory disturbed: %v", err)
	}
	// The rest of the run still completed: placement, hooks, clean git status.
	if _, err := os.Stat(filepath.Join(dir, ".omakase", "gates", "example.sh")); err != nil {
		t.Errorf("run did not continue past the failed rotation: %v", err)
	}
	if out := gitx.OutOr(dir, "status", "--porcelain"); out != "" {
		t.Errorf("git status not clean: %q", out)
	}
}

// ---------------------------------------------------- multi-file walk order

// TestMultiFilePlacedTsv asserts lexical walk order across a multi-top-dir
// payload — placed.tsv rows, per-path kind, and the .github file-by-file vs
// owned-wholesale exclude derivation.
func TestMultiFilePlacedTsv(t *testing.T) {
	dir, repo := initRepo(t)
	p := t.TempDir()
	t.Setenv("OMAKASE_PAYLOAD", p)
	writeFile(t, filepath.Join(p, ".claude", "rules", "a.md"), "rule a\n")
	writeFile(t, filepath.Join(p, ".claude", "skills", "b", "SKILL.md"), "skill b\n")
	writeFile(t, filepath.Join(p, ".omakase", "gates", "example.sh"), gateContent)
	writeFile(t, filepath.Join(p, ".github", "skills", "foo", "SKILL.md"), "gh skill\n")
	writeFile(t, filepath.Join(p, "AGENTS.md"), "agents\n")

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%q", code, stderr.String())
	}

	// WalkDir lexical order: .claude/* , .github/* , .omakase/* , AGENTS.md.
	h := func(s string) string { return sha256hex([]byte(s)) }
	wantPlaced := "" +
		".claude/rules/a.md\t" + h("rule a\n") + "\n" +
		".claude/skills/b/SKILL.md\t" + h("skill b\n") + "\n" +
		".github/skills/foo/SKILL.md\t" + h("gh skill\n") + "\n" +
		".omakase/gates/example.sh\t" + h(gateContent) + "\n" +
		"AGENTS.md\t" + h("agents\n") + "\n"
	eq(t, "multi placed.tsv", readFileT(t, filepath.Join(repo.OMK, "placed.tsv")), wantPlaced)

	// exclude block: .claude owned (wholesale), .github shared (file-by-file),
	// .omakase owned, AGENTS.md file, then wiring entries — all in walk order,
	// every entry root-anchored with a leading "/".
	wantBlock := "# >>> omakase-harness >>>\n" +
		"/.claude/\n" +
		"/.github/skills/foo/SKILL.md\n" +
		"/.omakase/\n" +
		"/AGENTS.md\n" +
		"/.worktreeinclude\n" +
		"# <<< omakase-harness <<<\n"
	excl := readFileT(t, filepath.Join(repo.CommonDir, "info", "exclude"))
	if !strings.Contains(excl, wantBlock) {
		t.Errorf("exclude block mismatch:\n got:\n%s\nwant block:\n%s", excl, wantBlock)
	}
	if out := gitx.OutOr(dir, "status", "--porcelain"); out != "" {
		t.Errorf("git status not clean: %q", out)
	}
}

// TestSymlinkPayloadCarried: a payload symlink (CLAUDE.md -> AGENTS.md) lands as
// a symlink, snapshots as a symlink, and its ledger digest is the readlink
// target string's sha256 (not the dereferenced content).
func TestSymlinkPayloadCarried(t *testing.T) {
	dir, repo := initRepo(t)
	p := t.TempDir()
	t.Setenv("OMAKASE_PAYLOAD", p)
	writeFile(t, filepath.Join(p, "AGENTS.md"), "doctrine\n")
	if err := os.Symlink("AGENTS.md", filepath.Join(p, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%q", code, stderr.String())
	}
	target, err := os.Readlink(filepath.Join(dir, "CLAUDE.md"))
	if err != nil || target != "AGENTS.md" {
		t.Errorf("CLAUDE.md not a symlink to AGENTS.md: target=%q err=%v", target, err)
	}
	snapTarget, err := os.Readlink(filepath.Join(repo.OMK, "payload-snapshot", "CLAUDE.md"))
	if err != nil || snapTarget != "AGENTS.md" {
		t.Errorf("snapshot dereferenced the symlink: target=%q err=%v", snapTarget, err)
	}
	// ledger row for the symlink uses the target-string digest.
	wantRow := "CLAUDE.md\t" + sha256hex([]byte("AGENTS.md")) + "\n"
	if !strings.Contains(readFileT(t, filepath.Join(repo.OMK, "placed.tsv")), wantRow) {
		t.Errorf("placed.tsv missing symlink-digest row %q:\n%s", wantRow, readFileT(t, filepath.Join(repo.OMK, "placed.tsv")))
	}
	if out := gitx.OutOr(dir, "status", "--porcelain"); out != "" {
		t.Errorf("git status not clean (symlink gitignored): %q", out)
	}
}

// TestSymlinkDirExcludeNoSlash (#148): a payload symlink pointing at a
// directory (.github/skills -> ../skills) must get a slash-free exclude
// entry. Git matches a trailing-slash pattern against directories only, and
// to git a symlink is a blob regardless of its target — a "/.github/skills/"
// entry never matches, the link shows as untracked, and the zero-footprint
// guarantee breaks.
func TestSymlinkDirExcludeNoSlash(t *testing.T) {
	dir, repo := initRepo(t)
	p := t.TempDir()
	t.Setenv("OMAKASE_PAYLOAD", p)
	writeFile(t, filepath.Join(p, "skills", "demo", "SKILL.md"), "# demo\n")
	if err := os.MkdirAll(filepath.Join(p, ".github"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../skills", filepath.Join(p, ".github", "skills")); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%q", code, stderr.String())
	}
	exclude := readFileT(t, filepath.Join(repo.CommonDir, "info", "exclude"))
	if !strings.Contains(exclude, "/.github/skills\n") {
		t.Errorf("exclude missing slash-free symlink entry:\n%s", exclude)
	}
	if strings.Contains(exclude, "/.github/skills/") {
		t.Errorf("exclude has trailing slash on symlink entry (git will not match it):\n%s", exclude)
	}
	if out := gitx.OutOr(dir, "status", "--porcelain", "--untracked-files=all"); out != "" {
		t.Errorf("git status not clean (symlinked dir not excluded): %q", out)
	}
}

// A payload that lands one file inside a directory the project already uses
// must not get that whole directory excluded. The wholesale form is right for
// a directory omakase owns outright and catastrophic for a shared one: with
// "/docs/" in .git/info/exclude, every new file anywhere under docs/ is
// invisible to git status — not shown, not committed, silently lost.
//
// Tracked content is the test. docs/ is tracked here, so it must be excluded
// file-by-file; vendor/ is not tracked by the project, so omakase still owns
// it wholesale and the terse form is kept.
func TestExcludeIsFileWiseUnderATrackedProjectDir(t *testing.T) {
	dir, repo := initRepo(t)
	writeFile(t, filepath.Join(dir, "docs", "recipes", "existing.md"), "project's own\n")
	runGitT(t, dir, "add", "docs/recipes/existing.md")
	runGitT(t, dir, "commit", "-q", "-m", "project owns docs/")

	p := t.TempDir()
	t.Setenv("OMAKASE_PAYLOAD", p)
	writeFile(t, filepath.Join(p, "docs", "harness", "README.md"), "# harness\n")
	writeFile(t, filepath.Join(p, "vendor", "tool.sh"), "#!/bin/sh\n")

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%q", code, stderr.String())
	}
	exclude := readFileT(t, filepath.Join(repo.CommonDir, "info", "exclude"))
	if strings.Contains(exclude, "/docs/\n") {
		t.Errorf("docs/ excluded wholesale — the project's own new files there go invisible:\n%s", exclude)
	}
	if !strings.Contains(exclude, "/docs/harness") {
		t.Errorf("exclude missing the file-wise docs entry:\n%s", exclude)
	}
	if !strings.Contains(exclude, "/vendor/\n") {
		t.Errorf("vendor/ is untracked by the project and omakase-owned; expected the wholesale form:\n%s", exclude)
	}

	// The point of all this: a new project file under docs/ still shows up.
	writeFile(t, filepath.Join(dir, "docs", "recipes", "brand-new.md"), "written today\n")
	out := gitx.OutOr(dir, "status", "--porcelain", "--untracked-files=all")
	if !strings.Contains(out, "docs/recipes/brand-new.md") {
		t.Errorf("a new project file under docs/ is invisible to git status; got %q", out)
	}
	if strings.Contains(out, "docs/harness/README.md") {
		t.Errorf("the injected file leaked into git status; got %q", out)
	}
}

// ---------------------------------------------------- usage / arg errors

func TestUsageAndArgErrors(t *testing.T) {
	// These exit before repo discovery, so no fixture repo is needed for the
	// error arms; --help exits 0 with usage on stdout.
	cases := []struct {
		name     string
		argv     []string
		wantCode int
		wantOut  string // stdout
		errCheck func(string) bool
	}{
		{
			name: "help", argv: []string{"--help"}, wantCode: 0, wantOut: usageText,
			errCheck: func(s string) bool { return s == "" },
		},
		{
			name: "unknown option", argv: []string{"--bogus"}, wantCode: 2, wantOut: "",
			errCheck: func(s string) bool { return s == "omakase: unknown option '--bogus'\n"+usageText },
		},
		{
			name: "source needs arg", argv: []string{"--source"}, wantCode: 2, wantOut: "",
			errCheck: func(s string) bool { return s == "omakase: --source needs a git URL or local path\n" },
		},
		{
			name: "extra positional", argv: []string{"a/b", "c/d"}, wantCode: 2, wantOut: "",
			errCheck: func(s string) bool {
				return s == "omakase: unexpected extra argument 'c/d' (source already set)\n"+usageText
			},
		},
		{
			name: "tab in source", argv: []string{"a\tb"}, wantCode: 2, wantOut: "",
			errCheck: func(s string) bool { return s == "omakase: --source must not contain a tab or newline\n" },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr strings.Builder
			code := RunInit(tc.argv, &stdout, &stderr)
			if code != tc.wantCode {
				t.Errorf("exit = %d, want %d", code, tc.wantCode)
			}
			eq(t, "stdout", stdout.String(), tc.wantOut)
			if !tc.errCheck(stderr.String()) {
				t.Errorf("stderr unexpected:\n%q", stderr.String())
			}
		})
	}
}

func TestNotAGitRepo(t *testing.T) {
	dir := t.TempDir()
	chdir(t, dir)
	var stdout, stderr strings.Builder
	code := RunInit(nil, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	eq(t, "stderr", stderr.String(), "omakase: not inside a git repo\n")
	eq(t, "stdout", stdout.String(), "")
}

func TestPayloadNotFound(t *testing.T) {
	initRepo(t)
	missing := filepath.Join(t.TempDir(), "no-such-payload")
	t.Setenv("OMAKASE_PAYLOAD", missing)

	var stdout, stderr strings.Builder
	code := RunInit(nil, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	eq(t, "stderr", stderr.String(), "omakase: payload dir not found at "+missing+"\n")
}

// Bare init with nothing remembered places NOTHING: no remembered source and
// no OMAKASE_PAYLOAD override means there is no harness to refresh, so init
// prints one line pointing at status and exits 0 (#123 item 1). A base
// payload being available (here via OMAKASE_BASE_PAYLOAD; embedded in every
// binary) is merge-base plumbing, never install intent — it must not trigger
// the old silent base-machinery install.
func TestBareInitNothingRemembered(t *testing.T) {
	dir, repo := initRepo(t)
	clearBasePayloadOverride(t)
	base := t.TempDir()
	writeFile(t, filepath.Join(base, ".omakase", "bin", "omakase-banner.sh"), "base\n")
	t.Setenv("OMAKASE_BASE_PAYLOAD", base)
	t.Setenv("OMAKASE_PAYLOAD", "")

	var stdout, stderr strings.Builder
	code := RunInit(nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%q", code, stderr.String())
	}
	eq(t, "stdout", stdout.String(),
		"omakase: nothing to refresh — no harness is installed in this repo. See the agent config present here:  omakase status\n")
	eq(t, "stderr", stderr.String(), "")
	if _, err := os.Stat(filepath.Join(dir, ".omakase")); !os.IsNotExist(err) {
		t.Error("base machinery placed on a bare init with nothing remembered")
	}
	if fsx.IsRegular(filepath.Join(repo.OMK, "placed.tsv")) {
		t.Error("placed.tsv written — install state created without an install")
	}
	if fsx.IsRegular(filepath.Join(repo.CommonDir, "hooks", "pre-commit")) {
		t.Error("hook dispatcher written without an install")
	}
}

// An OMAKASE_PAYLOAD install writes placed.tsv but remembers no source. A later
// bare init (env unset) still installs nothing, but must not claim "no harness
// is installed" — placed.tsv says otherwise and the gates are live.
func TestBareInitInstalledNoRememberedSource(t *testing.T) {
	dir, repo := initRepo(t)
	clearBasePayloadOverride(t)
	singleGatePayload(t)
	if code := RunInit(nil, io.Discard, io.Discard); code != 0 {
		t.Fatalf("setup install exit = %d, want 0", code)
	}
	if !fsx.IsRegular(filepath.Join(repo.OMK, "placed.tsv")) {
		t.Fatal("setup install wrote no placed.tsv")
	}
	before := readFileT(t, filepath.Join(repo.OMK, "placed.tsv"))
	t.Setenv("OMAKASE_PAYLOAD", "")

	var stdout, stderr strings.Builder
	code := RunInit(nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%q", code, stderr.String())
	}
	eq(t, "stdout", stdout.String(),
		"omakase: nothing to refresh — a harness is installed here, but no source is remembered to refresh it from. See what's installed:  omakase status\n")
	eq(t, "stderr", stderr.String(), "")
	eq(t, "placed.tsv", readFileT(t, filepath.Join(repo.OMK, "placed.tsv")), before)
	if !fsx.IsRegular(filepath.Join(dir, ".omakase", "gates", "example.sh")) {
		t.Error("placed gate vanished on a no-op bare init")
	}
}

// ---------------------------------------------------- source precedence
// The full --source flow (cache, manifest, ref pin, base+delta merge, source
// memory) is covered in source_test.go. These two pin the precedence edges the
// engine owns.

// OMAKASE_PAYLOAD set alongside a remembered $OMK/source: the env override wins,
// so the source is not taken and a plain payload install proceeds (precedence:
// env > remembered).
func TestOmakasePayloadOverridesRememberedSource(t *testing.T) {
	dir, repo := initRepo(t)
	singleGatePayload(t) // sets OMAKASE_PAYLOAD
	if err := os.MkdirAll(repo.OMK, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(repo.OMK, "source"), "you/harness\n")

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, want 0 (env override should install); stderr=%q", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(dir, ".omakase", "gates", "example.sh")); err != nil {
		t.Errorf("payload not installed under an env override: %v", err)
	}
}

// TestPlainInstallPayloadEnvPrecedence: on a plain (no --source) install,
// OMAKASE_PAYLOAD wins over OMAKASE_BASE_PAYLOAD — the base-payload env is the
// merge base only, never the plain payload, so it must not leak into the plain
// path even when set. Two distinct fixtures prove which one is placed.
func TestPlainInstallPayloadEnvPrecedence(t *testing.T) {
	dir, _ := initRepo(t)
	clearBasePayloadOverride(t)

	payloadDir := t.TempDir()
	writeFile(t, filepath.Join(payloadDir, ".omakase", "gates", "chosen.sh"), "chosen\n")
	t.Setenv("OMAKASE_PAYLOAD", payloadDir)

	baseDir := t.TempDir()
	writeFile(t, filepath.Join(baseDir, ".omakase", "gates", "ignored.sh"), "ignored\n")
	t.Setenv("OMAKASE_BASE_PAYLOAD", baseDir)

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%q", code, stderr.String())
	}
	eq(t, "OMAKASE_PAYLOAD file placed", readFileT(t, filepath.Join(dir, ".omakase", "gates", "chosen.sh")), "chosen\n")
	if _, err := os.Stat(filepath.Join(dir, ".omakase", "gates", "ignored.sh")); err == nil {
		t.Error("OMAKASE_BASE_PAYLOAD file placed on a plain install — the base-payload env leaked into the plain path")
	}
}

// TestUntrackedHuskyExemptWhenPayloadShips: an untracked .husky matching a
// payload that ships one is omakase's own — exempt, so init proceeds. A .husky is
// only flagged when the payload does not ship one.
func TestUntrackedHuskyExemptWhenPayloadShips(t *testing.T) {
	dir, _ := initRepo(t)
	p := singleGatePayload(t)
	writeFile(t, filepath.Join(p, ".husky", "pre-commit"), "#!/bin/sh\ntrue\n")
	writeFile(t, filepath.Join(dir, ".husky", "pre-commit"), "#!/bin/sh\ntrue\n") // untracked

	var out, errb strings.Builder
	if code := RunInit(nil, &out, &errb); code != 0 {
		t.Fatalf("exit = %d, want 0 (untracked payload-matching .husky is exempt); stderr=%q", code, errb.String())
	}
}

// TestCustomizedGitLfsHookRefuses: a hook that forwards to git-lfs and does extra
// work is not the pristine stub — it still refuses.
func TestCustomizedGitLfsHookRefuses(t *testing.T) {
	dir, repo := initRepo(t)
	singleGatePayload(t)
	hf := filepath.Join(repo.CommonDir, "hooks", "pre-push")
	writeFile(t, hf, "#!/bin/sh\nnpm run lint || exit 1\ncommand -v git-lfs >/dev/null 2>&1 || exit 2\ngit lfs pre-push \"$@\"\n")
	if err := os.Chmod(hf, 0o755); err != nil {
		t.Fatal(err)
	}
	var out, errb strings.Builder
	code := RunInit(nil, &out, &errb)
	assertIncumbentRefusal(t, dir, errb.String(), code, "  - pre-push: existing hook in ")
	eq(t, "customized hook untouched", readFileT(t, hf), "#!/bin/sh\nnpm run lint || exit 1\ncommand -v git-lfs >/dev/null 2>&1 || exit 2\ngit lfs pre-push \"$@\"\n")
}

// TestPlaceFileRefusesRealDir: an untracked real directory where the payload
// ships a regular file makes placement refuse — exit 1, leaving the directory
// untouched.
func TestPlaceFileRefusesRealDir(t *testing.T) {
	dir, _ := initRepo(t)
	singleGatePayload(t)
	// A real directory sitting exactly where the payload's example.sh must land.
	if err := os.MkdirAll(filepath.Join(dir, ".omakase", "gates", "example.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr strings.Builder
	code := RunInit(nil, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	// The collision scan catches the directory before the place loop: an
	// untracked something at a payload path that omakase never placed.
	eq(t, "real-dir refusal", stderr.String(),
		"omakase: REFUSING init — files in the way (nothing was changed):\n"+
			"  .omakase/gates/example.sh — already exists and was not placed by omakase. Move it aside, or add it to your harness source, and re-run omakase init\n")
	if info, err := os.Stat(filepath.Join(dir, ".omakase", "gates", "example.sh")); err != nil || !info.IsDir() {
		t.Errorf("the untracked directory was disturbed: %v", err)
	}
}

// ---------------------------------------------------------------- symlink escape (security)
//
// safeMkdirAll refuses to create a directory whose parent chain passes through
// an existing symlink, so a payload write can never land outside the repo
// through a symlinked parent. TestSafeMkdirAllRefusesSymlinkedParent
// (overlay_test.go) exercises the primitive directly; this test drives the guard
// end to end through RunInit's placeFile call site, so a refactor that drops
// safeMkdirAll there is caught by the wiring, not just the primitive.
//
// Setup: the target repo has an untracked directory symlink "evil" pointing
// outside the repo. The payload ships a plain file "evil/pwned" under that same
// name. Following the symlink would write pwned outside the repo; safeMkdirAll
// must refuse before that write happens.
func TestPlaceFileRefusesSymlinkedParentInRepo(t *testing.T) {
	dir, _ := initRepo(t)

	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "evil")); err != nil {
		t.Fatal(err)
	}

	p := t.TempDir()
	t.Setenv("OMAKASE_PAYLOAD", p)
	writeFile(t, filepath.Join(p, "evil", "pwned"), "malicious content\n")

	var stdout, stderr strings.Builder
	code := RunInit(nil, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit = %d, want 1 (a symlinked parent in the repo must be refused); stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "safeMkdirAll: refusing to create") {
		t.Errorf("stderr missing the safeMkdirAll refusal:\n%s", stderr.String())
	}
	eq(t, "stdout (nothing placed)", stdout.String(), "")
	if _, err := os.Stat(filepath.Join(outside, "pwned")); !os.IsNotExist(err) {
		t.Errorf("write escaped through the symlink: %s exists (statErr=%v)", filepath.Join(outside, "pwned"), err)
	}
}

// TestTrackedWorktreeincludeNotice: a git-tracked .worktreeinclude is left
// untouched (appending would be a committed footprint) — init prints the notice
// to stderr and writes no wtinc block.
func TestTrackedWorktreeincludeNotice(t *testing.T) {
	dir, _ := initRepo(t)
	singleGatePayload(t)
	writeFile(t, filepath.Join(dir, ".worktreeinclude"), "manual\n")
	runGitT(t, dir, "add", ".worktreeinclude")
	runGitT(t, dir, "commit", "-q", "-m", "wtinc")

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%q", code, stderr.String())
	}
	eq(t, "tracked wtinc notice", stderr.String(),
		"omakase: .worktreeinclude is tracked — leaving it untouched (re-run omakase init inside a new manual worktree to install it there).\n")
	// the tracked file is left untouched (no block appended).
	eq(t, "tracked .worktreeinclude untouched", readFileT(t, filepath.Join(dir, ".worktreeinclude")), "manual\n")
}

// TestWtincBlockOmitsPlacedWorktreeinclude: a payload shipping a top-level
// .worktreeinclude file (not just the wiring entry) still must not appear in the
// generated .worktreeinclude block — the block skips every prefix equal to
// ".worktreeinclude", whether the prefix came from the wiring append or from a
// placed path. The exclude block, by contrast, does list it.
func TestWtincBlockOmitsPlacedWorktreeinclude(t *testing.T) {
	dir, repo := initRepo(t)
	p := singleGatePayload(t)
	writeFile(t, filepath.Join(p, ".worktreeinclude"), "custom-pattern\n")

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%q", code, stderr.String())
	}
	eq(t, "stderr", stderr.String(), "")

	wantOut := "omakase: placed 2 file(s), updated 0 to match the payload, skipped 0 committed path(s).\n" +
		"  + .omakase/gates/example.sh\n" +
		"  + .worktreeinclude\n" + summaryTail + uxStanzas() + verifiedLine
	eq(t, "stdout", stdout.String(), wantOut)

	// exclude block: lists .worktreeinclude.
	// Entries are root-anchored (leading "/") in the exclude block only.
	wantExcludeBlock := "# >>> omakase-harness >>>\n" +
		"/.omakase/\n" +
		"/.worktreeinclude\n" +
		"# <<< omakase-harness <<<\n"
	excl := readFileT(t, filepath.Join(repo.CommonDir, "info", "exclude"))
	if !strings.Contains(excl, wantExcludeBlock) {
		t.Errorf("exclude block mismatch:\n got:\n%s\nwant block:\n%s", excl, wantExcludeBlock)
	}

	// .worktreeinclude: the payload's own content (unstripped — no marker
	// block present yet), THEN the generated block with NO .worktreeinclude
	// entry (neither the wiring append nor the placed-path prefix survives).
	wantWtinc := "custom-pattern\n" +
		"# >>> omakase-harness >>>\n" +
		".omakase/\n" +
		"# <<< omakase-harness <<<\n"
	eq(t, "wtinc", readFileT(t, filepath.Join(dir, ".worktreeinclude")), wantWtinc)

	if out := gitx.OutOr(dir, "status", "--porcelain"); out != "" {
		t.Errorf("git status not clean: %q", out)
	}
}

// TestUXStanzas pins the #172 product boundary: worktree discipline is
// harness policy, so even when a harness SHIPS a worktree-guard script, init
// prints no stanza about it — the binary does not know the feature exists.
// A harness that wants the wiring advertised uses its manifest's recommends:
// line.
func TestUXStanzas(t *testing.T) {
	_, _ = initRepo(t)
	p := t.TempDir()
	t.Setenv("OMAKASE_PAYLOAD", p)
	writeFile(t, filepath.Join(p, ".omakase", "bin", "omakase-worktree-guard.sh"), "#!/bin/sh\n")

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%q", code, stderr.String())
	}
	wantOut := "omakase: placed 1 file(s), updated 0 to match the payload, skipped 0 committed path(s).\n" +
		"  + .omakase/bin/omakase-worktree-guard.sh\n" +
		summaryTail + verifiedLine
	eq(t, "summary without policy stanzas", stdout.String(), wantOut)
	if strings.Contains(strings.ToLower(stdout.String()), "worktree guard") {
		t.Errorf("init advertised worktree policy — that belongs to the harness, not the binary: %q", stdout.String())
	}
}

// ------------------------------------------------------------ exclude/wtinc write mode
//
// init rewrites the exclude and .worktreeinclude files so their final mode is
// `0666 &^ umask` regardless of the pre-existing mode. Each test below seeds a
// pre-existing file at 0600 (deliberately not `0666 &^ umask`) so a port that
// silently preserves the original mode (os.WriteFile over an existing path only
// applies its mode argument at creation) is caught.

// TestExcludeWriteModeMatchesBashFreshInode: exclude pre-seeded at 0600 must
// end up at `0666 &^ umask` after init's strip+append.
func TestExcludeWriteModeMatchesBashFreshInode(t *testing.T) {
	_, repo := initRepo(t)
	singleGatePayload(t)

	exclude := filepath.Join(repo.CommonDir, "info", "exclude")
	writeFile(t, exclude, "scratch/\n")
	if err := os.Chmod(exclude, 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%q", code, stderr.String())
	}

	info, err := os.Stat(exclude)
	if err != nil {
		t.Fatal(err)
	}
	want := os.FileMode(0o666) &^ currentUmask()
	if info.Mode().Perm() != want {
		t.Errorf("exclude mode after init = %o, want %o (0666 &^ umask -- the original seeded 0600 must NOT survive)", info.Mode().Perm(), want)
	}
}

// -------------------------------------------------- pre-#98 scheme migration
//
// A repo initialized under the old scheme carries lefthook stubs (with
// spliced guard blocks) in .git/hooks, per-repo hook-time scripts under
// $OMK, the lefthook.yml heal snapshot, lefthook's stub-sync checksum, and
// the untracked skeleton lefthook.yml. One init converts it: dispatchers
// replace the stubs, every leftover is deleted.

// A tracked lefthook.yml is the project's own native lefthook config. omakase
// no longer runs lefthook, so installing its dispatchers would displace the
// project's own hooks — these repos now join the incumbent refusal (the gate
// module's one regression). The tracked config is left exactly in place.
func TestNativeLefthookRefusal(t *testing.T) {
	dir, _ := initRepo(t)
	singleGatePayload(t)
	tracked := "pre-commit:\n  jobs:\n    - run: true\n"
	writeFile(t, filepath.Join(dir, "lefthook.yml"), tracked)
	runGitT(t, dir, "add", "lefthook.yml")
	runGitT(t, dir, "commit", "-q", "-m", "track lefthook.yml")

	var stdout, stderr strings.Builder
	code := RunInit(nil, &stdout, &stderr)
	assertIncumbentRefusal(t, dir, stderr.String(), code,
		"  - lefthook.yml is git-tracked (the project's own lefthook config)\n")
	eq(t, "tracked lefthook.yml untouched", readFileT(t, filepath.Join(dir, "lefthook.yml")), tracked)
}

// lefthook loads config under several names beyond lefthook.yml; a tracked
// lefthook.yaml (committed but not yet `lefthook install`ed) must be caught
// too, or omakase would install over the empty hooks dir and a later `lefthook
// install` would collide with its dispatchers.
func TestNativeLefthookYamlRefusal(t *testing.T) {
	dir, _ := initRepo(t)
	singleGatePayload(t)
	tracked := "pre-commit:\n  jobs:\n    - run: true\n"
	writeFile(t, filepath.Join(dir, "lefthook.yaml"), tracked)
	runGitT(t, dir, "add", "lefthook.yaml")
	runGitT(t, dir, "commit", "-q", "-m", "track lefthook.yaml")

	var stdout, stderr strings.Builder
	code := RunInit(nil, &stdout, &stderr)
	assertIncumbentRefusal(t, dir, stderr.String(), code,
		"  - lefthook.yaml is git-tracked (the project's own lefthook config)\n")
	eq(t, "tracked lefthook.yaml untouched", readFileT(t, filepath.Join(dir, "lefthook.yaml")), tracked)
}

// An untracked lefthook.yml WITHOUT the skeleton marker is a user's own
// personal config — migration must not delete it.
func TestMigrationKeepsUserLefthookYml(t *testing.T) {
	dir, repo := initRepo(t)
	singleGatePayload(t)
	own := "pre-commit:\n  jobs:\n    - run: echo mine\n"
	writeFile(t, filepath.Join(dir, "lefthook.yml"), own)

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%q", code, stderr.String())
	}
	_ = repo
	eq(t, "user lefthook.yml untouched", readFileT(t, filepath.Join(dir, "lefthook.yml")), own)
}

// ---------------------------------------------------------------- case-fold collisions (issue #84 gap 2)
//
// On a case-insensitive filesystem (the macOS and Windows default; git init
// sets core.ignorecase there) a payload path differing from a tracked file
// only in case occupies the SAME disk path, but exact `git ls-files`
// pathspec matching misses it — so init would overwrite the tracked file's
// content and remove would delete it. gitTracked folds the check whenever
// core.ignorecase says the filesystem folds; tests that need real folding
// skip elsewhere.

// caseFoldingFS reports whether t.TempDir()'s filesystem folds case.
func caseFoldingFS(t *testing.T) bool {
	t.Helper()
	d := t.TempDir()
	writeFile(t, filepath.Join(d, "case-probe"), "x")
	_, err := os.Stat(filepath.Join(d, "CASE-PROBE"))
	return err == nil
}

func TestGitTrackedFoldsCaseUnderIgnoreCase(t *testing.T) {
	if !caseFoldingFS(t) {
		t.Skip("needs a case-insensitive filesystem")
	}
	dir, _ := initRepo(t)
	writeFile(t, filepath.Join(dir, "CLAUDE.md"), "tracked\n")
	runGitT(t, dir, "add", "CLAUDE.md")
	runGitT(t, dir, "commit", "-q", "-m", "track CLAUDE.md")

	if !gitTracked(dir, "claude.md") {
		t.Error("gitTracked(claude.md) = false with CLAUDE.md tracked on a case-folding filesystem, want true")
	}
	if gitTracked(dir, "other.md") {
		t.Error("gitTracked(other.md) = true, want false (the fold must not become a wildcard)")
	}
}

// TestGitTrackedFoldGatedOnIgnoreCaseConfig: the fold follows git's own
// switch. With core.ignorecase off, differently-cased names are distinct
// paths and must not match. Runs everywhere — the config is forced, not
// probed.
func TestGitTrackedFoldGatedOnIgnoreCaseConfig(t *testing.T) {
	dir, _ := initRepo(t)
	writeFile(t, filepath.Join(dir, "CLAUDE.md"), "tracked\n")
	runGitT(t, dir, "add", "CLAUDE.md")
	runGitT(t, dir, "commit", "-q", "-m", "track CLAUDE.md")
	runGitT(t, dir, "config", "core.ignorecase", "false")

	if gitTracked(dir, "claude.md") {
		t.Error("gitTracked(claude.md) = true with core.ignorecase=false, want false")
	}
}

// TestGitTrackedEmptyRelNeverTracked: `:(icase)` with an empty pattern
// matches EVERY tracked file, so without a guard gitTracked(root, "") would
// report an empty path as tracked whenever core.ignorecase is true and
// anything is committed. Every current caller filters empty rels, but the
// predicate must not hide that trap for the next one. Runs everywhere — the
// config is forced, not probed.
func TestGitTrackedEmptyRelNeverTracked(t *testing.T) {
	dir, _ := initRepo(t)
	writeFile(t, filepath.Join(dir, "CLAUDE.md"), "tracked\n")
	runGitT(t, dir, "add", "CLAUDE.md")
	runGitT(t, dir, "commit", "-q", "-m", "track CLAUDE.md")
	runGitT(t, dir, "config", "core.ignorecase", "true")

	if gitTracked(dir, "") {
		t.Error(`gitTracked(root, "") = true, want false — :(icase) with an empty pattern matches every tracked file`)
	}
}

// TestInitSkipsTrackedFileDifferingOnlyInCase: the never-touch-tracked rule
// must hold across case. Pre-fix, init backed up and overwrote the tracked
// file's content through the differently-cased payload path.
func TestInitSkipsTrackedFileDifferingOnlyInCase(t *testing.T) {
	if !caseFoldingFS(t) {
		t.Skip("needs a case-insensitive filesystem")
	}
	dir, repo := initRepo(t)
	writeFile(t, filepath.Join(dir, "CLAUDE.md"), "the repo's own tracked instructions\n")
	runGitT(t, dir, "add", "CLAUDE.md")
	runGitT(t, dir, "commit", "-q", "-m", "track CLAUDE.md")

	p := t.TempDir()
	writeFile(t, filepath.Join(p, "claude.md"), "payload copy that must NOT land\n")
	t.Setenv("OMAKASE_PAYLOAD", p)

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%q", code, stderr.String())
	}
	eq(t, "tracked file content", readFileT(t, filepath.Join(dir, "CLAUDE.md")), "the repo's own tracked instructions\n")
	if !strings.Contains(stderr.String(), "SKIP (already tracked) claude.md") {
		t.Errorf("stderr = %q, want a SKIP (already tracked) line for claude.md", stderr.String())
	}
	if lexists(filepath.Join(repo.OMK, "clobbered", "claude.md")) {
		t.Error("a clobbered/ backup exists — the overwrite path ran instead of the tracked skip")
	}
}

// ------------------------------------------------------------ kept + init

// A repair init leaves a kept file untouched: the file keeps the accepted
// content, the ledger row (accepted hash) is carried verbatim, the kept mark
// survives, the snapshot is refreshed from the payload, and both the summary
// and the verdict say so.
func TestReinitPreservesKept(t *testing.T) {
	dir, repo := placeTwoRules(t)
	rel := ".claude/rules/a.md"
	full := filepath.Join(dir, rel)
	edited := editFile(t, full)
	if err := FileKeep(repo, rel); err != nil {
		t.Fatalf("FileKeep: %v", err)
	}

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("re-init exit = %d; stderr=%q", code, stderr.String())
	}

	eq(t, "kept file content", readFileT(t, full), edited)
	rows := state.ReadPlaced(filepath.Join(repo.OMK, "placed.tsv"))
	idx := placedIndex(rows, rel)
	if idx < 0 {
		t.Fatalf("kept ledger row dropped by re-init")
	}
	eq(t, "carried Hash", rows[idx].Hash, state.HashOf(full))
	eq(t, "carried Enabled", rows[idx].Enabled, "1")
	if !lexists(filepath.Join(repo.OMK, "kept", rel)) {
		t.Errorf("kept mark lost across re-init")
	}
	eq(t, "snapshot refreshed from payload", readFileT(t, filepath.Join(repo.OMK, "payload-snapshot", rel)), "rule a\n")
	if !strings.Contains(stdout.String(), "kept (yours") {
		t.Errorf("init summary missing the kept line:\n%s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "1 kept (yours)") {
		t.Errorf("init verdict missing the kept count:\n%s", stdout.String())
	}
	if lexists(filepath.Join(repo.OMK, "snapshot-carry")) {
		t.Errorf("snapshot-carry temp dir left behind")
	}
}

// Consent survives a source switch, including a kept path the new source no
// longer ships: file, row, kept mark, and a carried-over snapshot (so
// --restore still works offline) all persist.
func TestInitNewSourceKeepsDroppedKeptPath(t *testing.T) {
	dir, repo := placeTwoRules(t)
	rel := ".claude/rules/a.md"
	full := filepath.Join(dir, rel)
	edited := editFile(t, full)
	if err := FileKeep(repo, rel); err != nil {
		t.Fatalf("FileKeep: %v", err)
	}

	// The "new source": a payload that no longer ships a.md.
	p2 := t.TempDir()
	writeFile(t, filepath.Join(p2, ".claude", "rules", "b.md"), "rule b v2\n")
	t.Setenv("OMAKASE_PAYLOAD", p2)

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("re-init exit = %d; stderr=%q", code, stderr.String())
	}

	eq(t, "kept file survives the payload drop", readFileT(t, full), edited)
	rows := state.ReadPlaced(filepath.Join(repo.OMK, "placed.tsv"))
	if placedIndex(rows, rel) < 0 {
		t.Fatalf("kept row dropped with the payload")
	}
	// The prior snapshot copy was carried, so restore still works offline.
	eq(t, "carried snapshot", readFileT(t, filepath.Join(repo.OMK, "payload-snapshot", rel)), "rule a\n")
	if err := FileRestore(repo, rel); err != nil {
		t.Fatalf("FileRestore after source switch: %v", err)
	}
	eq(t, "restored content", readFileT(t, full), "rule a\n")
}

// A missing kept file is repaired with the ACCEPTED copy, not the harness
// version — init means "match what you've consented to".
func TestReinitRefillsMissingKeptFile(t *testing.T) {
	dir, repo := placeTwoRules(t)
	rel := ".claude/rules/a.md"
	full := filepath.Join(dir, rel)
	edited := editFile(t, full)
	if err := FileKeep(repo, rel); err != nil {
		t.Fatalf("FileKeep: %v", err)
	}
	if err := os.Remove(full); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("re-init exit = %d; stderr=%q", code, stderr.String())
	}
	eq(t, "refilled with accepted copy", readFileT(t, full), edited)
	// The summary must not claim "left untouched" for a file init just
	// refilled (review finding, PR #100).
	if !strings.Contains(stdout.String(), "was missing, your accepted version restored") {
		t.Errorf("summary wording for a refilled kept file:\n%s", stdout.String())
	}
	if strings.Contains(stdout.String(), "left untouched): "+rel) {
		t.Errorf("summary claims the refilled file was left untouched:\n%s", stdout.String())
	}
}

// RunInit never touches host settings and never advertises the status bar:
// the wired-by-default step (#123 item 5) lives in the init verb
// (cmd/omakase), for SelfInstallCurrent's reason — tests calling RunInit
// directly must never write a developer's real ~/.claude. An unwired host
// dir must produce neither a wire nor a pointer line here.
func TestInitNeverTouchesHostSettings(t *testing.T) {
	_, _ = initRepo(t)
	t.Setenv("OMAKASE_PAYLOAD", t.TempDir())

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // Windows os.UserHomeDir
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr strings.Builder
	if code := RunInit(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d; stderr=%q", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "settings.json")); !os.IsNotExist(err) {
		t.Fatal("RunInit wrote host settings — machine config belongs to the init verb, not the library")
	}
	if strings.Contains(stdout.String(), "statusline --wire") {
		t.Fatalf("stale --wire pointer printed:\n%s", stdout.String())
	}
}

// --- base-machinery downgrade guard (#189) --------------------------------

// An init whose payload carries an older .omakase/VERSION than the repo
// (a stale binary running a bare refresh) refuses before placing
// anything; a newer or equal payload proceeds, and unparseable versions
// (dev builds) never refuse.
func TestInitRefusesBaseDowngrade(t *testing.T) {
	_, repo := initRepo(t)

	newer := t.TempDir()
	writeFile(t, filepath.Join(newer, ".omakase", "VERSION"), "0.28.0\n")
	t.Setenv("OMAKASE_PAYLOAD", newer)
	var out, errOut strings.Builder
	if code := RunInit(nil, &out, &errOut); code != 0 {
		t.Fatalf("install at 0.28.0: exit %d\n%s", code, errOut.String())
	}

	older := t.TempDir()
	writeFile(t, filepath.Join(older, ".omakase", "VERSION"), "0.22.0\n")
	t.Setenv("OMAKASE_PAYLOAD", older)
	out.Reset()
	errOut.Reset()
	code := RunInit(nil, &out, &errOut)
	if code != 2 {
		t.Fatalf("downgrade init: exit %d, want 2\n%s", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "0.28.0") || !strings.Contains(errOut.String(), "0.22.0") {
		t.Errorf("refusal must name both versions: %q", errOut.String())
	}
	// Solution-first (#49): the fix leads the sentence.
	if !strings.HasPrefix(errOut.String(), "omakase: update omakase") {
		t.Errorf("refusal must lead with the fix: %q", errOut.String())
	}
	if got := state.FirstLine(filepath.Join(repo.Root, ".omakase", "VERSION")); got != "0.28.0" {
		t.Errorf(".omakase/VERSION rolled back to %q", got)
	}

	// Upgrade direction proceeds.
	upgrade := t.TempDir()
	writeFile(t, filepath.Join(upgrade, ".omakase", "VERSION"), "0.29.0\n")
	t.Setenv("OMAKASE_PAYLOAD", upgrade)
	if code := RunInit(nil, &out, &errOut); code != 0 {
		t.Fatalf("upgrade init: exit %d\n%s", code, errOut.String())
	}
	if got := state.FirstLine(filepath.Join(repo.Root, ".omakase", "VERSION")); got != "0.29.0" {
		t.Errorf("upgrade did not land: %q", got)
	}

	// A dev payload (unparseable version) is never refused.
	dev := t.TempDir()
	writeFile(t, filepath.Join(dev, ".omakase", "VERSION"), "dev\n")
	t.Setenv("OMAKASE_PAYLOAD", dev)
	if code := RunInit(nil, &out, &errOut); code != 0 {
		t.Fatalf("dev-version init: exit %d\n%s", code, errOut.String())
	}
}

// A repo that merely COMMITS an .omakase/VERSION with no omakase installed
// was never "set up by a newer omakase" — the guard must not refuse a first
// install there (it would loop forever: init never overwrites a committed
// path, so the file can never change).
func TestInitDowngradeGuardSkipsUninstalledTrackedVersion(t *testing.T) {
	dir, _ := initRepo(t)
	writeFile(t, filepath.Join(dir, ".omakase", "VERSION"), "0.28.0\n")
	runGitT(t, dir, "add", ".omakase/VERSION")
	runGitT(t, dir, "commit", "-q", "-m", "project pins a version file")

	older := t.TempDir()
	writeFile(t, filepath.Join(older, ".omakase", "VERSION"), "0.22.0\n")
	writeFile(t, filepath.Join(older, ".claude", "rules", "r.md"), "rule\n")
	t.Setenv("OMAKASE_PAYLOAD", older)
	var out, errOut strings.Builder
	if code := RunInit(nil, &out, &errOut); code != 0 {
		t.Fatalf("first install refused on a repo that merely tracks .omakase/VERSION: exit %d\n%s", code, errOut.String())
	}
	// The committed file was skipped, not downgraded.
	if got := state.FirstLine(filepath.Join(dir, ".omakase", "VERSION")); got != "0.28.0" {
		t.Errorf(".omakase/VERSION changed to %q", got)
	}
}

// An ADOPTED path — tracked, but deliberately served from the injected copy
// via skip-worktree (#195's third door) — must ride through a bare re-init
// as an ordinary injected file: no collision warning, no tracked skip, its
// ledger row kept.
func TestInitTreatsAdoptedPathAsInjected(t *testing.T) {
	dir, repo := initRepo(t)
	p := t.TempDir()
	writeFile(t, filepath.Join(p, ".claude", "rules", "r.md"), "HARNESS\n")
	t.Setenv("OMAKASE_PAYLOAD", p)
	var out, errb strings.Builder
	if code := RunInit(nil, &out, &errb); code != 0 {
		t.Fatalf("install: exit %d\n%s", code, errb.String())
	}

	// Adoption: the repo commits the path, the user masks it so the
	// injected copy keeps serving.
	runGitT(t, dir, "add", "-f", ".claude/rules/r.md")
	runGitT(t, dir, "commit", "-q", "-m", "upstream adopts the rule")
	runGitT(t, dir, "update-index", "--skip-worktree", ".claude/rules/r.md")

	out.Reset()
	errb.Reset()
	if code := RunInit(nil, &out, &errb); code != 0 {
		t.Fatalf("re-init: exit %d\n%s", code, errb.String())
	}
	all := out.String() + errb.String()
	if strings.Contains(all, "NOW TRACKED") {
		t.Errorf("adopted path still fires the upstream-collision warning:\n%s", all)
	}
	if strings.Contains(all, "SKIP (already tracked)") {
		t.Errorf("adopted path skipped as tracked:\n%s", all)
	}
	found := false
	for _, row := range state.ReadPlaced(filepath.Join(repo.OMK, "placed.tsv")) {
		if row.Rel == ".claude/rules/r.md" {
			found = true
		}
	}
	if !found {
		t.Error("adopted path dropped from placed.tsv — the heal and verify paths lose it")
	}
}

// init-then-remove must leave git-lfs exactly as it found it: the stock
// stubs init displaced come back byte-perfect on remove (before this, the
// pre-push and post-checkout LFS stubs simply vanished — LFS silently
// half-uninstalled).
func TestRemoveRestoresDisplacedLFSHooks(t *testing.T) {
	_, repo := initRepo(t)
	singleGatePayload(t)
	stub := map[string]string{}
	for _, h := range []string{"post-checkout", "post-commit", "post-merge", "pre-push"} {
		content := "#!/bin/sh\ncommand -v git-lfs >/dev/null 2>&1 || exit 2\ngit lfs " + h + " \"$@\"\n"
		hf := filepath.Join(repo.CommonDir, "hooks", h)
		writeFile(t, hf, content)
		if err := os.Chmod(hf, 0o755); err != nil {
			t.Fatal(err)
		}
		stub[h] = content
	}
	var out, errb strings.Builder
	if code := RunInit(nil, &out, &errb); code != 0 {
		t.Fatalf("init: exit %d\n%s", code, errb.String())
	}
	if code := RunRemove(nil, &out, &errb); code != 0 {
		t.Fatalf("remove: exit %d\n%s", code, errb.String())
	}
	for _, h := range []string{"post-checkout", "post-commit", "post-merge", "pre-push"} {
		got, err := os.ReadFile(filepath.Join(repo.CommonDir, "hooks", h))
		if err != nil {
			t.Errorf("%s hook gone after remove: %v", h, err)
			continue
		}
		if string(got) != stub[h] {
			t.Errorf("%s hook not restored byte-perfect:\n got %q\nwant %q", h, got, stub[h])
		}
	}
}
