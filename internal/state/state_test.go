package state

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// AGENTS.md's sha256: printf '%s' "AGENTS.md" | shasum -a 256
const sha256OfAgentsMDString = "a54ff182c7e8acf56acfd6e4b9c3ff41e2c41a31c9b211b2deb9df75d9a478f9"

// newTestRepo builds a real temp git repo: t.TempDir() + `git init` + the
// user.email/user.name/commit.gpgsign config every repo-scoped test in this
// suite relies on so a commit never blocks on signing/identity.
func newTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGitT(t, dir, "init", "-q")
	runGitT(t, dir, "config", "user.email", "t@t")
	runGitT(t, dir, "config", "user.name", "t")
	runGitT(t, dir, "config", "commit.gpgsign", "false")
	return dir
}

func runGitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	// Background maintenance off: a detached auto-gc can still be writing
	// .git/objects when TempDir cleanup deletes the tree (flaked in CI).
	cmd := exec.Command("git", append([]string{"-c", "gc.auto=0", "-c", "maintenance.auto=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func writeFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, rel), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// ---------------------------------------------------------------- Discover

func TestDiscover(t *testing.T) {
	dir := newTestRepo(t)

	repo, err := Discover(dir)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}

	wantRoot, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	gotRoot, err := filepath.EvalSymlinks(repo.Root)
	if err != nil {
		t.Fatal(err)
	}
	if gotRoot != wantRoot {
		t.Errorf("Root = %q, want %q", repo.Root, dir)
	}
	if repo.CommonDir != filepath.Join(gotRoot, ".git") {
		t.Errorf("CommonDir = %q, want %q", repo.CommonDir, filepath.Join(gotRoot, ".git"))
	}
	if repo.OMK != filepath.Join(repo.CommonDir, "omakase") {
		t.Errorf("OMK = %q, want %q", repo.OMK, filepath.Join(repo.CommonDir, "omakase"))
	}
}

func TestDiscoverNotARepo(t *testing.T) {
	dir := t.TempDir()
	if _, err := Discover(dir); err == nil {
		t.Error("Discover outside a git repo: want error, got nil")
	}
}

// ---------------------------------------------------------------- HashOf

func TestHashOfSymlink(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "CLAUDE.md")
	if err := os.Symlink("AGENTS.md", link); err != nil {
		t.Fatal(err)
	}
	if got := HashOf(link); got != sha256OfAgentsMDString {
		t.Errorf("HashOf(symlink) = %q, want %q", got, sha256OfAgentsMDString)
	}
}

func TestHashOfRegularFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "AGENTS.md")
	writeFile(t, dir, "AGENTS.md", "AGENTS.md")
	if got := HashOf(p); got != sha256OfAgentsMDString {
		t.Errorf("HashOf(file) = %q, want %q", got, sha256OfAgentsMDString)
	}
}

func TestHashOfMissing(t *testing.T) {
	dir := t.TempDir()
	if got := HashOf(filepath.Join(dir, "nope")); got != "" {
		t.Errorf("HashOf(missing) = %q, want \"\"", got)
	}
}

// ---------------------------------------------------------------- IsDrifted

func TestIsDrifted(t *testing.T) {
	dir := newTestRepo(t)

	// tracked.txt: committed, then modified in the worktree. Tracked files
	// are never drifted — upstream (git) owns them.
	writeFile(t, dir, "tracked.txt", "original\n")
	trackedLedgerHash := HashOf(filepath.Join(dir, "tracked.txt")) // hash at "placement" time
	runGitT(t, dir, "add", "tracked.txt")
	runGitT(t, dir, "commit", "-q", "-m", "init")
	writeFile(t, dir, "tracked.txt", "modified\n")

	// untracked.txt: never committed, modified after its ledger hash was recorded.
	writeFile(t, dir, "untracked.txt", "original\n")
	untrackedLedgerHash := HashOf(filepath.Join(dir, "untracked.txt"))
	writeFile(t, dir, "untracked.txt", "modified\n")

	cases := []struct {
		name       string
		rel        string
		ledgerHash string
		enabled    string
		want       bool
	}{
		{"tracked file modified in worktree: not drifted, git owns it", "tracked.txt", trackedLedgerHash, "1", false},
		{"untracked file modified: drifted", "untracked.txt", untrackedLedgerHash, "1", true},
		{"disabled (0): never drifted", "untracked.txt", untrackedLedgerHash, "0", false},
		{"disabled (empty): never drifted", "untracked.txt", untrackedLedgerHash, "", false},
		{"missing file: not drifted (its own state)", "missing.txt", "deadbeef", "1", false},
		{"empty ledger hash: not drifted", "untracked.txt", "", "1", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsDrifted(dir, tc.rel, tc.ledgerHash, tc.enabled); got != tc.want {
				t.Errorf("IsDrifted(%q, ledgerHash=%q, enabled=%q) = %v, want %v", tc.rel, tc.ledgerHash, tc.enabled, got, tc.want)
			}
		})
	}
}

// ---------------------------------------------------------------- ReadPlaced

func TestReadPlaced(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "placed.tsv")
	content := "rel1\thash1\n" + // current 2-field format
		"rel2\thash2\textra\n" + // 3rd field ignored (no sidecar meaning)
		"rel3\n" + // short row: Hash empty
		// empty Rel: dropped. Exercises ReadPlaced's drop-empty-Rel rule in
		// isolation.
		"\thash4\n"
	writeFile(t, dir, "placed.tsv", content)

	got := ReadPlaced(p)
	want := []PlacedRow{
		{Rel: "rel1", Hash: "hash1", Enabled: "1"},
		{Rel: "rel2", Hash: "hash2", Enabled: "1"},
		{Rel: "rel3", Hash: "", Enabled: "1"},
	}

	if len(got) != len(want) {
		t.Fatalf("ReadPlaced: got %d rows, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestReadPlacedLegacyFiveColumn(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "placed.tsv")
	content := "rel1\tkind1\tsrc1\thash1\t1\n" + // legacy enabled row
		"rel2\tkind2\tsrc2\thash2\t0\n" + // legacy in-column disable honored
		"rel3\tkind3\tsrc3\thash3\t1\textra\n" // 6th tab absorbed, still enabled
	writeFile(t, dir, "placed.tsv", content)

	got := ReadPlaced(p)
	want := []PlacedRow{
		{Rel: "rel1", Hash: "hash1", Enabled: "1"},
		{Rel: "rel2", Hash: "hash2", Enabled: "0"},
		{Rel: "rel3", Hash: "hash3", Enabled: "1"},
	}

	if len(got) != len(want) {
		t.Fatalf("ReadPlaced: got %d rows, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestReadPlacedDisabledFilesSidecar(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "placed.tsv")
	writeFile(t, dir, "placed.tsv", "rel1\thash1\nrel2\thash2\n")
	writeFile(t, dir, DisabledFilesName, "rel2\n")

	got := ReadPlaced(p)
	want := []PlacedRow{
		{Rel: "rel1", Hash: "hash1", Enabled: "1"},
		{Rel: "rel2", Hash: "hash2", Enabled: "0"},
	}
	if len(got) != len(want) {
		t.Fatalf("ReadPlaced: got %d rows, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestWriteDisabledFilesRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if err := WriteDisabledFiles(dir, map[string]bool{"b.txt": true, "a.txt": true}); err != nil {
		t.Fatalf("WriteDisabledFiles: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, DisabledFilesName))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "a.txt\nb.txt\n" {
		t.Errorf("sidecar bytes = %q, want %q", got, "a.txt\nb.txt\n")
	}
	// An empty set removes the file.
	if err := WriteDisabledFiles(dir, nil); err != nil {
		t.Fatalf("WriteDisabledFiles(empty): %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, DisabledFilesName)); !os.IsNotExist(err) {
		t.Errorf("sidecar still exists after empty write (err=%v)", err)
	}
}

func TestReadPlacedMissing(t *testing.T) {
	dir := t.TempDir()
	if got := ReadPlaced(filepath.Join(dir, "nope.tsv")); got != nil {
		t.Errorf("ReadPlaced(missing) = %+v, want nil", got)
	}
}

// ---------------------------------------------------------------- CountNonEmptyLines

func TestCountNonEmptyLines(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.txt")
	// two non-empty lines, one empty line, final line has no trailing newline.
	writeFile(t, dir, "f.txt", "a\n\nb")
	if got := CountNonEmptyLines(p); got != 2 {
		t.Errorf("CountNonEmptyLines = %d, want 2", got)
	}
}

func TestCountNonEmptyLinesMissing(t *testing.T) {
	dir := t.TempDir()
	if got := CountNonEmptyLines(filepath.Join(dir, "nope")); got != 0 {
		t.Errorf("CountNonEmptyLines(missing) = %d, want 0", got)
	}
}

// ---------------------------------------------------------------- LatestVerdicts

func TestLatestVerdicts(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "ledger.tsv")
	content := "100\tgateA\tpass\tsha1\n" +
		"100\tgateA\tfail\tsha2\n" + // equal epoch: later row still wins (ts>=seen)
		"50\tgateA\tpass\tsha3\n" + // earlier epoch: must not override
		"abc\tgateB\tpass\tsha4\n" + // non-numeric epoch: dropped
		"200\tgateB\tpass\tsha5\n" +
		"10\tgateC\n" // fewer than 4 fields: dropped
	writeFile(t, dir, "ledger.tsv", content)

	got := LatestVerdicts(p)

	want := map[string]Verdict{
		"gateA": {Epoch: 100, Verdict: "fail"},
		"gateB": {Epoch: 200, Verdict: "pass"},
	}
	if len(got) != len(want) {
		t.Fatalf("LatestVerdicts: got %d gates, want %d: %+v", len(got), len(want), got)
	}
	for gate, wantV := range want {
		if gotV, ok := got[gate]; !ok || gotV != wantV {
			t.Errorf("LatestVerdicts[%q] = %+v (ok=%v), want %+v", gate, gotV, ok, wantV)
		}
	}
}

func TestLatestVerdictsMissing(t *testing.T) {
	dir := t.TempDir()
	got := LatestVerdicts(filepath.Join(dir, "nope.tsv"))
	if len(got) != 0 {
		t.Errorf("LatestVerdicts(missing) = %+v, want empty map", got)
	}
}

// ---------------------------------------------------------------- FirstLine

func TestFirstLine(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "source")
	writeFile(t, dir, "source", "owner/repo\nsecond line\n")
	if got := FirstLine(p); got != "owner/repo" {
		t.Errorf("FirstLine = %q, want %q", got, "owner/repo")
	}
}

func TestFirstLineEmptyFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "empty")
	writeFile(t, dir, "empty", "")
	if got := FirstLine(p); got != "" {
		t.Errorf("FirstLine(empty) = %q, want \"\"", got)
	}
}

func TestFirstLineMissing(t *testing.T) {
	dir := t.TempDir()
	if got := FirstLine(filepath.Join(dir, "nope")); got != "" {
		t.Errorf("FirstLine(missing) = %q, want \"\"", got)
	}
}

// ---------------------------------------------------------------- WritePlaced

func TestWritePlacedHappyPathExactBytes(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "placed.tsv")
	rows := []PlacedRow{
		{Rel: ".claude/rules/a.md", Hash: "abc123"},
		{Rel: "AGENTS.md", Hash: "def456"},
	}

	if err := WritePlaced(p, rows); err != nil {
		t.Fatalf("WritePlaced: %v", err)
	}

	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	// Hand-computed literal: printf '%s\t%s\n' per row.
	want := ".claude/rules/a.md\tabc123\n" +
		"AGENTS.md\tdef456\n"
	if string(got) != want {
		t.Errorf("WritePlaced bytes = %q, want %q", got, want)
	}
}

func TestWritePlacedEmptyRowsTruncates(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "placed.tsv")
	writeFile(t, dir, "placed.tsv", "stale\trow\tfrom\tprior\trun\n")

	if err := WritePlaced(p, nil); err != nil {
		t.Fatalf("WritePlaced(nil): %v", err)
	}

	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("WritePlaced(nil) left %d stale bytes, want a truncated (empty) file: %q", len(got), got)
	}
}

func TestWritePlacedRefusesEmptyField(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "placed.tsv")
	rows := []PlacedRow{
		{Rel: "AGENTS.md", Hash: ""},
	}
	if err := WritePlaced(p, rows); err == nil {
		t.Error("WritePlaced with an empty field: want error, got nil")
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Error("WritePlaced refused an invalid row but still wrote a file")
	}
}

func TestWritePlacedRefusesTabInField(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "placed.tsv")
	rows := []PlacedRow{
		{Rel: "AGENTS.md", Hash: "ab\tc"},
	}
	if err := WritePlaced(p, rows); err == nil {
		t.Error("WritePlaced with a tab embedded in a field: want error, got nil")
	}
}

func TestWritePlacedRefusesNewlineInField(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "placed.tsv")
	rows := []PlacedRow{
		{Rel: "AGENTS.md", Hash: "abc\ndef"},
	}
	if err := WritePlaced(p, rows); err == nil {
		t.Error("WritePlaced with a newline embedded in a field: want error, got nil")
	}
}

func TestWritePlacedRefusalLeavesNoPartialWriteAcrossMultipleRows(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "placed.tsv")
	rows := []PlacedRow{
		{Rel: "AGENTS.md", Hash: "abc"}, // valid
		{Rel: "CLAUDE.md", Hash: ""},    // invalid: empty Hash
	}
	if err := WritePlaced(p, rows); err == nil {
		t.Fatal("WritePlaced: want error for the malformed second row, got nil")
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Error("a later invalid row must not leave an earlier valid row written (validate before writing)")
	}
}

func TestWritePlacedRefusalLeavesPreexistingFileUntouched(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "placed.tsv")
	original := "AGENTS.md\tdoc\tpayload\tabc\t1\n"
	writeFile(t, dir, "placed.tsv", original)

	rows := []PlacedRow{{Rel: "CLAUDE.md", Hash: ""}} // invalid: empty Hash
	if err := WritePlaced(p, rows); err == nil {
		t.Fatal("WritePlaced: want error for the malformed row, got nil")
	}

	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != original {
		t.Errorf("a failed WritePlaced call must leave a pre-existing file byte-identical; got %q, want %q", got, original)
	}
}

func TestWritePlacedOverwritesExistingFileWholesale(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "placed.tsv")
	writeFile(t, dir, "placed.tsv", "old1\told2\told3\told4\told5\nsecondstale\tk\ts\th\t1\n")

	rows := []PlacedRow{{Rel: "new.md", Hash: "xyz"}}
	if err := WritePlaced(p, rows); err != nil {
		t.Fatalf("WritePlaced: %v", err)
	}

	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	want := "new.md\txyz\n"
	if string(got) != want {
		t.Errorf("WritePlaced bytes = %q, want %q (must regenerate wholesale, not append)", got, want)
	}
}

// ---------------------------------------------------------------- WorktreeRoots

// evalSymlinksT resolves symlinks for path comparison: t.TempDir() on macOS
// lives behind the /var -> /private/var symlink, while git prints resolved
// paths.
func evalSymlinksT(t *testing.T, p string) string {
	t.Helper()
	out, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWorktreeRootsSingleCheckout(t *testing.T) {
	dir := newTestRepo(t)
	runGitT(t, dir, "commit", "-q", "--allow-empty", "-m", "init")

	got := WorktreeRoots(dir)
	if len(got) != 1 || evalSymlinksT(t, got[0]) != evalSymlinksT(t, dir) {
		t.Errorf("WorktreeRoots = %v, want just %q", got, dir)
	}
}

func TestWorktreeRootsMainFirstThenLinked(t *testing.T) {
	dir := newTestRepo(t)
	runGitT(t, dir, "commit", "-q", "--allow-empty", "-m", "init")
	wt1 := filepath.Join(t.TempDir(), "wt1")
	wt2 := filepath.Join(t.TempDir(), "wt2")
	runGitT(t, dir, "worktree", "add", "-q", "-b", "b1", wt1)
	runGitT(t, dir, "worktree", "add", "-q", "-b", "b2", wt2)

	got := WorktreeRoots(dir)
	if len(got) != 3 {
		t.Fatalf("WorktreeRoots returned %d entries, want 3: %v", len(got), got)
	}
	for i, want := range []string{dir, wt1, wt2} {
		if evalSymlinksT(t, got[i]) != evalSymlinksT(t, want) {
			t.Errorf("WorktreeRoots[%d] = %q, want %q", i, got[i], want)
		}
	}
}

// TestWorktreeRootsDeletedDirStillListed: a worktree whose directory was
// deleted but never pruned stays in git's list, so it must stay in ours —
// the caller decides how to treat an unreachable root.
func TestWorktreeRootsDeletedDirStillListed(t *testing.T) {
	dir := newTestRepo(t)
	runGitT(t, dir, "commit", "-q", "--allow-empty", "-m", "init")
	wt := filepath.Join(t.TempDir(), "gone")
	runGitT(t, dir, "worktree", "add", "-q", "-b", "gone", wt)
	if err := os.RemoveAll(wt); err != nil {
		t.Fatal(err)
	}

	got := WorktreeRoots(dir)
	if len(got) != 2 {
		t.Errorf("WorktreeRoots returned %d entries, want 2 (deleted-but-unpruned worktree must still be listed): %v", len(got), got)
	}
}

// TestWorktreeRootsBareEntrySkipped: a bare repository's own entry has no
// checkout to sweep and must be dropped from the list.
func TestWorktreeRootsBareEntrySkipped(t *testing.T) {
	src := newTestRepo(t)
	runGitT(t, src, "commit", "-q", "--allow-empty", "-m", "init")
	bare := filepath.Join(t.TempDir(), "bare.git")
	runGitT(t, src, "clone", "-q", "--bare", src, bare)
	wt := filepath.Join(t.TempDir(), "wt")
	runGitT(t, bare, "worktree", "add", "-q", "-b", "b", wt)

	got := WorktreeRoots(wt)
	if len(got) != 1 || evalSymlinksT(t, got[0]) != evalSymlinksT(t, wt) {
		t.Errorf("WorktreeRoots = %v, want just %q (bare entry skipped)", got, wt)
	}
}

// TestWorktreeRootsNotARepoFallsBackToRoot: on any git failure the list is
// the passed root alone, so a caller's per-worktree walk degrades to
// single-checkout behavior instead of skipping the checkout teardown.
func TestWorktreeRootsNotARepoFallsBackToRoot(t *testing.T) {
	dir := t.TempDir()
	got := WorktreeRoots(dir)
	if len(got) != 1 || got[0] != dir {
		t.Errorf("WorktreeRoots = %v, want [%q]", got, dir)
	}
}

// TestWorktreeRootsPathWithNewlineAndSpace: non-z porcelain prints paths
// verbatim, so a newline in a directory name splits one path across two
// output lines — truncating the real worktree (never swept) to a prefix that
// may name an unrelated existing directory (wrongly swept). NUL-terminated
// output keeps every byte of the path in one record.
func TestWorktreeRootsPathWithNewlineAndSpace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("NTFS forbids newline in file names — the hostile path cannot exist")
	}
	dir := newTestRepo(t)
	runGitT(t, dir, "commit", "-q", "--allow-empty", "-m", "init")
	wtNL := filepath.Join(t.TempDir(), "wt\nevil")
	wtSP := filepath.Join(t.TempDir(), "wt sp")
	runGitT(t, dir, "worktree", "add", "-q", "-b", "bnl", wtNL)
	runGitT(t, dir, "worktree", "add", "-q", "-b", "bsp", wtSP)

	got := WorktreeRoots(dir)
	if len(got) != 3 {
		t.Fatalf("WorktreeRoots returned %d entries, want 3: %q", len(got), got)
	}
	for i, want := range []string{dir, wtNL, wtSP} {
		if evalSymlinksT(t, got[i]) != evalSymlinksT(t, want) {
			t.Errorf("WorktreeRoots[%d] = %q, want %q", i, got[i], want)
		}
	}
}

// ---------------------------------------------------------------- TrackedUnder

func TestTrackedUnderListsOnlyTrackedMatches(t *testing.T) {
	dir := newTestRepo(t)
	if err := os.Mkdir(filepath.Join(dir, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "AGENTS.md", "tracked\n")
	writeFile(t, dir, filepath.Join(".claude", "rules.md"), "tracked\n")
	writeFile(t, dir, "untracked.md", "not added\n")
	runGitT(t, dir, "add", "AGENTS.md", ".claude/rules.md")

	got := TrackedUnder(dir, []string{"AGENTS.md", ".claude", "untracked.md"})
	want := []string{".claude/rules.md", "AGENTS.md"} // git's own (sorted) order
	if len(got) != len(want) {
		t.Fatalf("TrackedUnder = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("TrackedUnder[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

// -z is load-bearing: newline-terminated ls-files C-quotes a name with a
// space-and-quote or a control character, and a quoted name never matches a
// path read from disk.
func TestTrackedUnderKeepsHostileNamesRaw(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip(`NTFS forbids " and newline in file names`)
	}
	dir := newTestRepo(t)
	rel := "a \"quoted\"\nname.md"
	writeFile(t, dir, rel, "x\n")
	runGitT(t, dir, "add", "--", rel)

	got := TrackedUnder(dir, []string{"."})
	if len(got) != 1 || got[0] != rel {
		t.Errorf("TrackedUnder = %q, want [%q]", got, rel)
	}
}

func TestTrackedUnderNotARepoIsEmpty(t *testing.T) {
	if got := TrackedUnder(t.TempDir(), []string{"AGENTS.md"}); got != nil {
		t.Errorf("TrackedUnder outside a git repo = %q, want nil", got)
	}
}

func TestTrackedUnderNoMatchIsEmpty(t *testing.T) {
	dir := newTestRepo(t)
	if got := TrackedUnder(dir, []string{"AGENTS.md"}); got != nil {
		t.Errorf("TrackedUnder = %q, want nil", got)
	}
}

// ---------------------------------------------------------------- SkipWorktreeUnder

func TestSkipWorktreeUnderOnlyCountsSkipWorktree(t *testing.T) {
	dir := newTestRepo(t)
	writeFile(t, dir, "AGENTS.md", "skipped\n")
	writeFile(t, dir, "CLAUDE.md", "plain\n")
	writeFile(t, dir, "RULES.md", "assumed unchanged\n")
	runGitT(t, dir, "add", "AGENTS.md", "CLAUDE.md", "RULES.md")
	runGitT(t, dir, "commit", "-q", "-m", "init")
	runGitT(t, dir, "update-index", "--skip-worktree", "AGENTS.md")
	// assume-unchanged is a much weaker promise git feels free to break, so
	// its lowercase status letter must not read as a deliberate overlay.
	runGitT(t, dir, "update-index", "--assume-unchanged", "RULES.md")

	got := SkipWorktreeUnder(dir, []string{"."})
	if !got["AGENTS.md"] {
		t.Error("skip-worktree path missing from the set")
	}
	if got["CLAUDE.md"] || got["RULES.md"] {
		t.Errorf("set must hold only skip-worktree paths, got %v", got)
	}
}

func TestSkipWorktreeUnderNotARepoIsNil(t *testing.T) {
	if got := SkipWorktreeUnder(t.TempDir(), []string{"."}); got != nil {
		t.Errorf("SkipWorktreeUnder outside a git repo = %v, want nil", got)
	}
}

func TestSkipWorktreeUnderNoneMarkedIsEmpty(t *testing.T) {
	dir := newTestRepo(t)
	writeFile(t, dir, "AGENTS.md", "plain\n")
	runGitT(t, dir, "add", "AGENTS.md")
	if got := SkipWorktreeUnder(dir, []string{"."}); len(got) != 0 {
		t.Errorf("SkipWorktreeUnder = %v, want empty", got)
	}
}

// ---------------------------------------------------------------- UserRel

// The ledger records slash-form paths on every platform; a Windows shell
// tab-completes backslashes, and on Unix a backslash is a legal filename
// byte that must survive untouched.
func TestUserRel(t *testing.T) {
	if got := UserRel(".claude/rules.md"); got != ".claude/rules.md" {
		t.Errorf("UserRel = %q, want unchanged slash form", got)
	}
	got := UserRel(`.claude\rules.md`)
	want := `.claude\rules.md`
	if runtime.GOOS == "windows" {
		want = ".claude/rules.md"
	}
	if got != want {
		t.Errorf("UserRel(backslash form) = %q, want %q", got, want)
	}
}
