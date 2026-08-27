package ctxlayers

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Yuncun/omakase-harness/internal/state"
)

// ---------------------------------------------------------------- fixtures

// newGitRepo builds a real temp git repo with an identity that never blocks a
// commit on signing.
func newGitRepo(t *testing.T) string {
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
	cmd := exec.Command("git", append([]string{"-c", "gc.auto=0", "-c", "maintenance.auto=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func writeFile(t *testing.T, dir, rel, body string) string {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// ------------------------------------------------------------ descriptionOf

// A skill body that contains a "description:" line must not be counted as
// part of the frontmatter description. Getting this wrong reports a skill
// index an order of magnitude larger than it is.
func TestDescriptionOfStopsAtFrontmatter(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "SKILL.md", `---
name: demo
description: Short and true.
---

# Demo

description: this line is body prose and must be ignored
`+strings.Repeat("filler filler filler\n", 200))

	got := descriptionOf(p)
	if got != "Short and true." {
		t.Fatalf("description = %q, want %q", got, "Short and true.")
	}
}

func TestDescriptionOfFoldsContinuationLines(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "SKILL.md", `---
description: first part
  second part
name: demo
---
body
`)
	if got, want := descriptionOf(p), "first part second part"; got != want {
		t.Fatalf("description = %q, want %q", got, want)
	}
}

func TestDescriptionOfNoFrontmatter(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "SKILL.md", "# Just a heading\n\ndescription: nope\n")
	if got := descriptionOf(p); got != "" {
		t.Fatalf("description = %q, want empty", got)
	}
}

// -------------------------------------------------------------- excerptOf

func TestExcerptOfSkipsStructure(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "r.md", `---
applyTo: "**"
---
# A Heading

- a bullet
> a quote

Real prose starts here and should be quoted.
`)
	got := excerptOf(p)
	if !strings.HasPrefix(got, "Real prose starts here") {
		t.Fatalf("excerpt = %q, want it to start with the prose line", got)
	}
}

func TestExcerptOfIgnoresCodeFences(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "r.md", "```bash\nnot prose at all\n```\n\nThe actual sentence.\n")
	if got := excerptOf(p); got != "The actual sentence." {
		t.Fatalf("excerpt = %q", got)
	}
}

func TestExcerptOfEmptyForPointerFile(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "r.md", "---\npaths:\n  - \"**\"\n---\n\n@../../.github/instructions/x.instructions.md\n")
	if got := excerptOf(p); got != "" {
		t.Fatalf("excerpt = %q, want empty so the pointer is not quoted as prose", got)
	}
}

// ---------------------------------------------------------- includeTargetOf

// The pointer files a harness places carry frontmatter above the @-include;
// skipping it is what makes them recognizable as pointers at all.
func TestIncludeTargetOfSkipsFrontmatter(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "r.md", "---\npaths:\n  - \"**\"\n---\n\n@../../.github/instructions/pr.instructions.md\n")
	if got, want := includeTargetOf(p), ".github/instructions/pr.instructions.md"; got != want {
		t.Fatalf("target = %q, want %q", got, want)
	}
}

func TestIncludeTargetOfRejectsMixedContent(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "r.md", "@../other.md\n\nBut also real prose.\n")
	if got := includeTargetOf(p); got != "" {
		t.Fatalf("target = %q, want empty when the file has its own content", got)
	}
}

func TestIncludeTargetOfRejectsMultipleIncludes(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "r.md", "@../a.md\n@../b.md\n")
	if got := includeTargetOf(p); got != "" {
		t.Fatalf("target = %q, want empty for a multi-include file", got)
	}
}

// ---------------------------------------------------------------- hostsFor

func TestHostsFor(t *testing.T) {
	cases := []struct {
		rel  string
		want []string
	}{
		// Copilot CLI's published list includes CLAUDE.md, so it is not a
		// Claude-only file even though the name suggests otherwise.
		{"CLAUDE.md", []string{"claude", "copilot"}},
		{"AGENTS.md", []string{"copilot"}},
		{".github/copilot-instructions.md", []string{"copilot"}},
		{".github/instructions/x.instructions.md", []string{"copilot"}},
		{".claude/rules/x.md", []string{"claude"}},
		{".claude/settings.json", []string{"claude"}},
		{".claude/skills/x/SKILL.md", []string{"claude", "copilot"}},
		{"something/unknown.md", []string{"claude", "copilot"}},
	}
	for _, c := range cases {
		got := hostsFor(c.rel)
		if strings.Join(got, ",") != strings.Join(c.want, ",") {
			t.Errorf("hostsFor(%q) = %v, want %v", c.rel, got, c.want)
		}
	}
}

// ----------------------------------------------------------------- tierFor

// Claiming a file is inert requires knowing the host. When detection fails,
// staying quiet is the only honest option.
func TestTierForUnknownHostNeverDemotes(t *testing.T) {
	if got := tierFor([]string{"claude"}, "", TierAlways); got != TierAlways {
		t.Fatalf("tier = %v, want TierAlways when the host is unknown", got)
	}
}

func TestTierForDemotesUnreadFile(t *testing.T) {
	if got := tierFor([]string{"claude"}, "copilot", TierAlways); got != TierInert {
		t.Fatalf("tier = %v, want TierInert", got)
	}
	if got := tierFor([]string{"claude", "copilot"}, "copilot", TierAlways); got != TierAlways {
		t.Fatalf("tier = %v, want TierAlways", got)
	}
}

// -------------------------------------------------------------- DetectHost

func TestDetectHost(t *testing.T) {
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	if got := DetectHost(env(map[string]string{"COPILOT_CLI": "1"})); got != "copilot" {
		t.Errorf("got %q, want copilot", got)
	}
	if got := DetectHost(env(map[string]string{"CLAUDECODE": "1"})); got != "claude" {
		t.Errorf("got %q, want claude", got)
	}
	if got := DetectHost(env(map[string]string{})); got != "" {
		t.Errorf("got %q, want empty", got)
	}
}

// ------------------------------------------------------------- text layout

func TestElideLeftKeepsFilename(t *testing.T) {
	got := elideLeft(".github/instructions/pr-discipline.instructions.md", 30)
	if runeLen(got) > 30 {
		t.Fatalf("elided to %d runes, want <= 30", runeLen(got))
	}
	if !strings.HasSuffix(got, "pr-discipline.instructions.md") {
		t.Fatalf("elided = %q, want the filename preserved", got)
	}
	if short := elideLeft("a.md", 30); short != "a.md" {
		t.Fatalf("short path was altered: %q", short)
	}
}

// --------------------------------------------------------------- overlap

// ------------------------------------------------------------------- Scan

func TestScanTiersAndCounts(t *testing.T) {
	root := newGitRepo(t)
	writeFile(t, root, "CLAUDE.md", "# Root\n\nThe project rule.\n")
	writeFile(t, root, ".github/instructions/pr.instructions.md", "---\napplyTo: \"**\"\n---\n\nPrefer one PR.\n")
	writeFile(t, root, "core/auth/CLAUDE.md", "# Auth\n\nNested guidance.\n")
	writeFile(t, root, ".agents/skills/demo/SKILL.md", "---\nname: demo\ndescription: Does a demo thing.\n---\n\nBody body body.\n")
	runGitT(t, root, "add", "-A")
	runGitT(t, root, "commit", "-qm", "init")

	repo, err := state.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	entries := Scan(repo, "", "copilot")

	byDisplay := map[string]Entry{}
	for _, e := range entries {
		byDisplay[e.Display] = e
	}

	if e, ok := byDisplay["CLAUDE.md"]; !ok || e.Tier != TierAlways {
		t.Fatalf("CLAUDE.md tier = %v (present=%v), want TierAlways", e.Tier, ok)
	}
	if e, ok := byDisplay["CLAUDE.md"]; ok && e.Prov != "committed" {
		t.Errorf("CLAUDE.md prov = %q, want committed", e.Prov)
	}

	// The nested file is aggregated and must not be loaded up front.
	nested, ok := byDisplay["1 nested instruction file"]
	if !ok {
		t.Fatalf("no nested-instruction aggregate in %v", displays(entries))
	}
	if nested.Tier != TierOnDemand {
		t.Errorf("nested tier = %v, want TierOnDemand", nested.Tier)
	}

	// Skills split into an always-loaded index and an idle body.
	idx, ok := byDisplay["1 skill description"]
	if !ok || idx.Tier != TierIndexed {
		t.Fatalf("skill index tier = %v (present=%v), want TierIndexed", idx.Tier, ok)
	}
	body, ok := byDisplay["1 skill body"]
	if !ok || body.Tier != TierOnTrigger {
		t.Fatalf("skill body tier = %v (present=%v), want TierOnTrigger", body.Tier, ok)
	}
	// The description is a small fraction of the file; the body carries the
	// rest. If these were equal the split would be measuring nothing.
	if idx.Bytes == 0 || body.Bytes == 0 || idx.Bytes >= body.Bytes {
		t.Errorf("index %d bytes vs body %d bytes: want a small index and a larger body", idx.Bytes, body.Bytes)
	}
}

// A repo with no instruction files anywhere must produce no rows, so the verb
// can say "nothing steers an agent here" instead of drawing an empty box.
func TestScanEmptyRepo(t *testing.T) {
	root := newGitRepo(t)
	repo, err := state.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := Scan(repo, "", "copilot"); len(got) != 0 {
		t.Fatalf("Scan returned %d entries for an empty repo: %v", len(got), displays(got))
	}
}

func TestTotalsOfExcludesInert(t *testing.T) {
	entries := []Entry{
		{Tier: TierAlways, Bytes: 400},
		{Tier: TierIndexed, Bytes: 200},
		{Tier: TierOnTrigger, Bytes: 800},
		{Tier: TierInert, Bytes: 9999},
	}
	loaded, idle := TotalsOf(entries)
	if loaded != 600 {
		t.Errorf("loaded = %d, want 600", loaded)
	}
	if idle != 800 {
		t.Errorf("idle = %d, want 800 (inert is neither loaded nor reachable)", idle)
	}
}

func displays(entries []Entry) []string {
	var out []string
	for _, e := range entries {
		out = append(out, e.Display)
	}
	return out
}

// ------------------------------------------------------------ scope parsing

// A rule scoped by frontmatter globs loads only when a matching file is
// touched. Reporting it as always-loaded overstates the per-turn cost by the
// whole file — on a rule-heavy harness, most of the page.
func TestScopeGlobsOfClaudePaths(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "r.md", "---\npaths:\n  - 'packages/data/**'\n  - \"docs/adr/**/*.md\"\n---\n\nBody.\n")
	got := scopeGlobsOf(p)
	if len(got) != 2 || got[0] != "packages/data/**" || got[1] != "docs/adr/**/*.md" {
		t.Errorf("scopeGlobsOf = %v", got)
	}
}

func TestScopeGlobsOfCopilotApplyTo(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "r.instructions.md", "---\napplyTo: \"src/**, lib/**\"\n---\n\nBody.\n")
	got := scopeGlobsOf(p)
	if len(got) != 2 || got[0] != "src/**" || got[1] != "lib/**" {
		t.Errorf("scopeGlobsOf = %v", got)
	}
}

// A match-everything glob is not a scope, and a file without frontmatter has
// none — both must read as unscoped (always loaded).
func TestScopeGlobsOfUnscoped(t *testing.T) {
	dir := t.TempDir()
	if got := scopeGlobsOf(writeFile(t, dir, "a.md", "---\napplyTo: \"**\"\n---\nBody.\n")); got != nil {
		t.Errorf("match-everything glob read as a scope: %v", got)
	}
	if got := scopeGlobsOf(writeFile(t, dir, "b.md", "Plain body, no frontmatter.\n")); got != nil {
		t.Errorf("frontmatter-free file read as scoped: %v", got)
	}
}

// The scan itself must tier a scoped rule ON DEMAND and an unscoped one
// always-loaded.
func TestScanTiersScopedRules(t *testing.T) {
	dir := newGitRepo(t)
	writeFile(t, dir, ".claude/rules/scoped.md", "---\npaths:\n  - 'pkg/**'\n---\n\nScoped body.\n")
	writeFile(t, dir, ".claude/rules/always.md", "Unscoped body.\n")
	repo, err := state.Discover(dir)
	if err != nil {
		t.Fatal(err)
	}
	tiers := map[string]Tier{}
	for _, e := range Scan(repo, "", "claude") {
		tiers[e.Display] = e.Tier
	}
	if tiers[".claude/rules/scoped.md"] != TierOnDemand {
		t.Errorf("scoped rule tier = %v, want ON DEMAND", tiers[".claude/rules/scoped.md"])
	}
	if tiers[".claude/rules/always.md"] != TierAlways {
		t.Errorf("unscoped rule tier = %v, want LOADED", tiers[".claude/rules/always.md"])
	}
}

// ------------------------------------------------------------ parent layer

// Claude Code loads every CLAUDE.md between the working directory and $HOME;
// a file two directories above the repo steers every session inside it and
// must appear on the page. Copilot does not walk up, so under a copilot host
// the same file is inert.
func TestParentLayerWalksUpToHome(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, "projects/CLAUDE.md", "Parent steering.\n")
	writeFile(t, home, "CLAUDE.md", "Home-level steering.\n")
	dir := filepath.Join(home, "projects", "repo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitT(t, dir, "init", "-q")
	repo, err := state.Discover(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []Entry
	for _, e := range Scan(repo, home, "claude") {
		if e.Group == "PARENT" {
			got = append(got, e)
		}
	}
	if len(got) != 2 {
		t.Fatalf("parent entries = %d, want 2 (%v)", len(got), got)
	}
	if got[0].Display != "~/projects/CLAUDE.md" || got[0].Tier != TierAlways {
		t.Errorf("nearest parent = %+v", got[0])
	}
	if got[1].Display != "~/CLAUDE.md" {
		t.Errorf("home-level parent = %+v", got[1])
	}
	for _, e := range Scan(repo, home, "copilot") {
		if e.Group == "PARENT" && e.Tier != TierInert {
			t.Errorf("parent CLAUDE.md not inert under copilot: %+v", e)
		}
	}
}

// ------------------------------------------------------------ symlink dedup

// CLAUDE.md as a symlink of AGENTS.md is one file with two names: one entry,
// bytes counted once, hosts unioned, and no self-overlap warning.
func TestProjectLayerDedupsSymlink(t *testing.T) {
	dir := newGitRepo(t)
	writeFile(t, dir, "AGENTS.md", "Shared steering for both hosts, written once.\n")
	if err := os.Symlink("AGENTS.md", filepath.Join(dir, "CLAUDE.md")); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	repo, err := state.Discover(dir)
	if err != nil {
		t.Fatal(err)
	}
	var rows []Entry
	for _, e := range Scan(repo, "", "") {
		if e.Group == "PROJECT" {
			rows = append(rows, e)
		}
	}
	if len(rows) != 1 {
		t.Fatalf("project rows = %d, want 1 (%v)", len(rows), rows)
	}
	e := rows[0]
	// The second name rides in Also, so the page's path cell reads
	// "CLAUDE.md → AGENTS.md" — the symlink fact as data, not annotation.
	if e.Display != "CLAUDE.md" || len(e.Also) != 1 || e.Also[0] != "AGENTS.md" {
		t.Errorf("display = %q, also = %v; want CLAUDE.md with AGENTS.md in Also", e.Display, e.Also)
	}
	if !contains(e.Hosts, "claude") || !contains(e.Hosts, "copilot") {
		t.Errorf("hosts = %v, want both", e.Hosts)
	}
}

// ------------------------------------------------------------ settings.json

// Settings are config, not steering — they never enter the context window as
// prose and must not appear as a token-costed layer.
func TestScanOmitsSettingsJSON(t *testing.T) {
	dir := newGitRepo(t)
	writeFile(t, dir, ".claude/settings.json", `{"hooks":{}}`)
	repo, err := state.Discover(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range Scan(repo, "", "") {
		if strings.Contains(e.Display, "settings.json") {
			t.Errorf("settings.json listed as a layer: %+v", e)
		}
	}
}

// ------------------------------------------------------------- render page

// renderFixture is a stable entry set exercising every section: two loaded
// rows (one a symlink pair), an indexed aggregate, a scoped rule, a trigger
// aggregate, and an inert file — with provenance spread across all three
// steering bands.
func renderFixture() []Entry {
	return []Entry{
		{Tier: TierAlways, Display: "CLAUDE.md", Bytes: 4000, Count: 1, Prov: "committed",
			Hosts: []string{"claude", "copilot"}, Excerpt: "Ship no change without tests.",
			Also: []string{"AGENTS.md"}},
		{Tier: TierAlways, Display: "~/.claude/CLAUDE.md", Bytes: 2000, Count: 1, Prov: "global",
			Hosts: []string{"claude"}, Excerpt: "Personal doctrine."},
		{Tier: TierIndexed, Display: "2 skill descriptions", Bytes: 800, Count: 2, Prov: "injected",
			Hosts: []string{"claude", "copilot"}},
		{Tier: TierOnDemand, Display: ".claude/rules/data.md", Bytes: 1200, Count: 1, Prov: "injected",
			Hosts: []string{"claude"}, Scope: []string{"pkg/**"}},
		{Tier: TierOnTrigger, Display: "2 skill bodies", Bytes: 6000, Count: 2, Prov: "injected",
			Hosts: []string{"claude", "copilot"}},
		{Tier: TierInert, Display: ".github/instructions/a.instructions.md", Bytes: 900, Count: 1, Prov: "injected",
			Hosts: []string{"copilot"}},
		{Tier: TierInert, Display: ".github/instructions/b.instructions.md", Bytes: 900, Count: 1, Prov: "injected",
			Hosts: []string{"copilot"}},
	}
}

// The detected-host terminal table: a bare section name, cost-descending
// bars, the inert files collapsed to one closing line. Rows are data only —
// no annotation prose, no totals, no on-demand section (the stack owns it).
func TestRenderTerminalDetectedHost(t *testing.T) {
	var b strings.Builder
	Render(&b, renderFixture(), "claude", false)
	got := b.String()

	if !strings.Contains(got, "LOADED EVERY TURN\n") {
		t.Errorf("bare section header missing:\n%s", got)
	}
	if strings.Contains(got, "tok (") || strings.Contains(got, "LOADED EVERY TURN —") {
		t.Errorf("header carries totals or suffixes:\n%s", got)
	}
	// Largest row carries the full-width bar; the symlink pair renders as an
	// arrow in the path cell.
	if !strings.Contains(got, strings.Repeat("█", barWidth)+"   ~1,000  CLAUDE.md → AGENTS.md") {
		t.Errorf("full bar row missing:\n%s", got)
	}
	if strings.Index(got, "CLAUDE.md") > strings.Index(got, "~/.claude/CLAUDE.md") {
		t.Errorf("loaded rows not cost-descending:\n%s", got)
	}
	if strings.Contains(got, "LOADS ON DEMAND") || strings.Contains(got, "path-scoped") {
		t.Errorf("on-demand content leaked into the every-turn table:\n%s", got)
	}
	if !strings.Contains(got, "unread by Claude Code: .github/instructions/ (2 files)") {
		t.Errorf("inert line missing or uncollapsed:\n%s", got)
	}
	if strings.Contains(got, "claude only") {
		t.Errorf("host tag printed:\n%s", got)
	}
}

// The undetected-host table: same bare header, no host tags, and no inert
// line (nothing can be called unread when the reader is unknown).
func TestRenderTerminalUndetectedHost(t *testing.T) {
	entries := renderFixture()
	// Undetected scans never demote to inert; re-tier the fixture the way
	// Scan(host="") would deliver it.
	for i := range entries {
		if entries[i].Tier == TierInert {
			entries[i].Tier = TierAlways
		}
	}
	var b strings.Builder
	Render(&b, entries, "", false)
	got := b.String()

	if strings.Contains(got, "only") || strings.Contains(got, "(Claude Code)") {
		t.Errorf("host tags or per-host totals printed:\n%s", got)
	}
	if !strings.Contains(got, "instructions/a.instructions.md") {
		t.Errorf("formerly-inert row missing from the union view:\n%s", got)
	}
	if strings.Contains(got, "unread by") {
		t.Errorf("inert line printed with no host detected:\n%s", got)
	}
}

// The markdown table mirrors the terminal for the skill relay: bar column,
// italic inert line, nothing else.
func TestRenderMarkdown(t *testing.T) {
	var b strings.Builder
	Render(&b, renderFixture(), "claude", true)
	got := b.String()
	for _, want := range []string{
		"### Loaded every turn",
		"| | ~tok | layer | says |",
		"| " + strings.Repeat("█", barWidth) + " | 1,000 | `CLAUDE.md → AGENTS.md` | Ship no change without tests. |",
		"_unread by Claude Code: .github/instructions/ (2 files)_",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("markdown page missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Loads on demand") {
		t.Errorf("on-demand section leaked into markdown:\n%s", got)
	}
}

// ------------------------------------------------------------ steering stack

// StackOf attributes bytes to bands by provenance and load state; inert
// entries belong to no band.
func TestStackOf(t *testing.T) {
	bands := StackOf(renderFixture())
	if len(bands) != 3 || bands[0].Name != "you" || bands[1].Name != "harness" || bands[2].Name != "project" {
		t.Fatalf("bands = %+v, want you/harness/project", bands)
	}
	if bands[0].Loaded != 2000 || bands[0].Idle != 0 {
		t.Errorf("you = %+v, want 2000 loaded", bands[0])
	}
	// Harness: 800 loaded (descriptions) + 1200+6000 idle; the two inert
	// files (900 each) must be excluded.
	if bands[1].Loaded != 800 || bands[1].Idle != 7200 {
		t.Errorf("harness = %+v, want 800 loaded / 7200 idle", bands[1])
	}
	if bands[2].Loaded != 4000 || bands[2].Idle != 0 {
		t.Errorf("project = %+v, want 4000 loaded", bands[2])
	}
}

// The terminal stack: legend on the header, solid+hollow bars scaled to the
// largest band, ~X.Xk numbers, and "— none" for an empty band.
func TestRenderStackTerminal(t *testing.T) {
	var b strings.Builder
	RenderStack(&b, renderFixture(), false)
	got := b.String()

	if !strings.Contains(got, "STEERING") || !strings.Contains(got, "█ every turn · ░ on demand") {
		t.Errorf("header or legend missing:\n%s", got)
	}
	// Harness is the largest band: solid cells then hollow cells.
	if !strings.Contains(got, "harness") || !strings.Contains(got, "█░") {
		t.Errorf("two-texture harness bar missing:\n%s", got)
	}
	for _, want := range []string{"~0.5k", "~2.0k", "~1.0k"} {
		if !strings.Contains(got, want) {
			t.Errorf("band number %q missing:\n%s", want, got)
		}
	}

	// An empty band says so; here nothing is committed, so project is empty.
	var b2 strings.Builder
	RenderStack(&b2, []Entry{
		{Tier: TierAlways, Display: "~/.claude/CLAUDE.md", Bytes: 2000, Prov: "global", Hosts: []string{"claude"}},
	}, false)
	if !strings.Contains(b2.String(), "harness   — none") || !strings.Contains(b2.String(), "project   — none") {
		t.Errorf("empty bands not marked:\n%s", b2.String())
	}
}

// The markdown stack is a table with the legend as the bar column's header.
func TestRenderStackMarkdown(t *testing.T) {
	var b strings.Builder
	RenderStack(&b, renderFixture(), true)
	got := b.String()
	for _, want := range []string{
		"### Steering",
		"| | █ every turn · ░ on demand | ~tok |",
		"| harness | █",
		"| project | ",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("markdown stack missing %q:\n%s", want, got)
		}
	}
}

// ------------------------------------------------------------------ RunShow

// The overview quotes only a sentence per layer, so the drill-in has to
// print the file whole — an exact repo-relative path, a "~/" personal path,
// and a substring of a scanned layer's display name all have to resolve.
func TestRunShowResolvesPathsAndSubstrings(t *testing.T) {
	root := newGitRepo(t)
	home := t.TempDir()
	writeFile(t, root, "CLAUDE.md", "# Root\n\nThe project rule.\n")
	writeFile(t, root, ".claude/rules/pr-discipline.md", "# PR discipline\n\nOne PR per change.\n")
	writeFile(t, home, ".claude/CLAUDE.md", "# Personal\n\nMy own rule.\n")
	runGitT(t, root, "add", "-A")
	runGitT(t, root, "commit", "-qm", "init")

	repo, err := state.Discover(root)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ name, arg, want string }{
		{"exact repo-relative path", "CLAUDE.md", "The project rule."},
		{"personal ~/ path", "~/.claude/CLAUDE.md", "My own rule."},
		{"substring of a scanned layer", "pr-discipline", "One PR per change."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr strings.Builder
			if code := RunShow(repo, home, tc.arg, &stdout, &stderr); code != 0 {
				t.Fatalf("RunShow = %d, want 0; stderr = %q", code, stderr.String())
			}
			if !strings.Contains(stdout.String(), tc.want) {
				t.Errorf("output missing the layer body %q:\n%s", tc.want, stdout.String())
			}
			if !strings.Contains(stdout.String(), "tokens, estimated") {
				t.Errorf("output missing the token-estimate header:\n%s", stdout.String())
			}
		})
	}
}

// An absolute path outside the repo still reads: you must be able to inspect
// a layer wherever it lives.
func TestRunShowAbsolutePathOutsideRepo(t *testing.T) {
	root := newGitRepo(t)
	repo, err := state.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	outside := writeFile(t, t.TempDir(), "loose.md", "# Loose\n\nNot in the repo.\n")

	var stdout, stderr strings.Builder
	if code := RunShow(repo, "", outside, &stdout, &stderr); code != 0 {
		t.Fatalf("RunShow = %d, want 0; stderr = %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Not in the repo.") {
		t.Errorf("output missing the file body:\n%s", stdout.String())
	}
}

// A body with no trailing newline must not run into the shell prompt.
func TestRunShowTerminatesUnterminatedBody(t *testing.T) {
	root := newGitRepo(t)
	writeFile(t, root, "CLAUDE.md", "# Root\n\nno trailing newline")
	repo, err := state.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr strings.Builder
	if code := RunShow(repo, "", "CLAUDE.md", &stdout, &stderr); code != 0 {
		t.Fatalf("RunShow = %d, want 0; stderr = %q", code, stderr.String())
	}
	if !strings.HasSuffix(stdout.String(), "\n") {
		t.Errorf("output must end with a newline:\n%q", stdout.String())
	}
}

func TestRunShowUnknownLayer(t *testing.T) {
	root := newGitRepo(t)
	repo, err := state.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr strings.Builder
	if code := RunShow(repo, "", "nope.md", &stdout, &stderr); code != 2 {
		t.Fatalf("RunShow = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "no layer matching") {
		t.Errorf("stderr must name the miss and point at status:\n%s", stderr.String())
	}
	if stdout.String() != "" {
		t.Errorf("stdout must stay empty on a miss:\n%s", stdout.String())
	}
}

// An ambiguous substring lists the candidates instead of reporting "not
// found" for something that was found twice.
func TestRunShowAmbiguousSubstringListsCandidates(t *testing.T) {
	root := newGitRepo(t)
	writeFile(t, root, ".claude/rules/style-go.md", "# Go style\n\nGofmt everything.\n")
	writeFile(t, root, ".claude/rules/style-md.md", "# Md style\n\nWrap at 80.\n")
	repo, err := state.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr strings.Builder
	if code := RunShow(repo, "", "style-", &stdout, &stderr); code != 2 {
		t.Fatalf("RunShow = %d, want 2; stderr = %q", code, stderr.String())
	}
	for _, want := range []string{"matches 2 layers", "style-go.md", "style-md.md"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr missing %q:\n%s", want, stderr.String())
		}
	}
}

// A directory named like a layer is not readable content: resolution must
// keep looking rather than handing ReadFile a directory.
func TestRunShowIgnoresDirectories(t *testing.T) {
	root := newGitRepo(t)
	if err := os.MkdirAll(filepath.Join(root, "docs.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	repo, err := state.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr strings.Builder
	if code := RunShow(repo, "", "docs.md", &stdout, &stderr); code != 2 {
		t.Fatalf("RunShow on a directory = %d, want 2; stdout = %q", code, stdout.String())
	}
}

// ----------------------------------------------------------------- dirBytes

// dirBytes totals only the markdown directly under dir: a subdirectory, a
// non-markdown file, and an empty file must not move the count.
func TestDirBytes(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "a.md", "aaaa")
	writeFile(t, dir, "b.md", "bb")
	writeFile(t, dir, "notes.txt", "ignored")
	writeFile(t, dir, "empty.md", "")
	writeFile(t, dir, "sub/deep.md", "not counted")

	bytes, count := dirBytes(dir)
	if bytes != 6 || count != 2 {
		t.Errorf("dirBytes = (%d bytes, %d files), want (6, 2)", bytes, count)
	}
}

func TestDirBytesMissingDir(t *testing.T) {
	bytes, count := dirBytes(filepath.Join(t.TempDir(), "absent"))
	if bytes != 0 || count != 0 {
		t.Errorf("dirBytes on a missing dir = (%d, %d), want (0, 0)", bytes, count)
	}
}

// ----------------------------------------------------------------- truncate

func TestTruncate(t *testing.T) {
	cases := []struct {
		name, in, want string
		n              int
	}{
		{name: "shorter than the cut", in: "short", n: 10, want: "short"},
		{name: "exactly the cut", in: "exactly10!", n: 10, want: "exactly10!"},
		{name: "breaks at a nearby space", in: "aaaaaaaaaaaaaaaaa bbbbbbb", n: 20, want: "aaaaaaaaaaaaaaaaa…"},
		{name: "cuts mid-word when no space is close", in: "alpha bcdefghijklmnop", n: 14, want: "alpha bcdefghi…"},
		{name: "drops trailing punctuation", in: "alpha beta, gamma delta", n: 12, want: "alpha beta…"},
		{name: "counts runes not bytes", in: "café café café", n: 9, want: "café café…"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := truncate(tc.in, tc.n); got != tc.want {
				t.Errorf("truncate(%q, %d) = %q, want %q", tc.in, tc.n, got, tc.want)
			}
		})
	}
}
