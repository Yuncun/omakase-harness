// Package steer implements the v2 switch model: a personal layer of
// steering-file changes (adds, edits, deletions) kept outside the repo
// and stamped onto the working copy while omakase is ON.
//
// Design record: issue #226 ("Design state v2" comment and addenda).
package steer

import "strings"

// A pattern names files omakase is willing to manage. The list must hold
// one property: nothing it matches is ever project code. Completeness is
// not required — unmatched steering files stay ordinary git changes.
type patternKind int

const (
	byBasename patternKind = iota // matches the filename at any depth
	byPrefix                      // matches everything under a directory
	byExact                       // matches one repo-relative path
)

type pattern struct {
	kind patternKind
	val  string
}

var managedPatterns = []pattern{
	// Filenames that are steering by name, at any depth (nested files count).
	{byBasename, "AGENTS.md"},
	{byBasename, "CLAUDE.md"},
	{byBasename, "GEMINI.md"},
	{byBasename, "CONVENTIONS.md"},
	{byBasename, ".cursorrules"},
	{byBasename, ".windsurfrules"},
	{byBasename, ".clinerules"},
	{byBasename, ".goosehints"},
	// Directories that hold only agent steering.
	{byPrefix, ".claude/"},
	{byPrefix, ".cursor/rules/"},
	{byPrefix, ".github/instructions/"},
	{byPrefix, ".github/prompts/"},
	{byPrefix, ".roo/"},
	{byPrefix, ".junie/"},
	{byPrefix, ".kiro/steering/"},
	// Single well-known files.
	{byExact, ".github/copilot-instructions.md"},
}

// Managed reports whether omakase is willing to manage the given
// repo-relative path (forward slashes, no leading "./").
func Managed(rel string) bool {
	rel = strings.TrimPrefix(rel, "./")
	base := rel
	if i := strings.LastIndexByte(rel, '/'); i >= 0 {
		base = rel[i+1:]
	}
	for _, p := range managedPatterns {
		switch p.kind {
		case byBasename:
			if base == p.val {
				return true
			}
		case byPrefix:
			if strings.HasPrefix(rel, p.val) {
				return true
			}
		case byExact:
			if rel == p.val {
				return true
			}
		}
	}
	return false
}

// skippedDirNames are directory names never entered by the disk walk
// and excluded from the HEAD enumeration: heavy generated trees where
// steering files are copies, not sources. BOTH enumerations must apply
// this list — a one-sided skip reads as a user deletion.
var skippedDirNames = map[string]bool{
	"node_modules": true, "vendor": true, "target": true,
	"dist": true, "build": true,
}

// underSkippedDir reports whether any segment of the repo-relative path
// is a skipped directory name.
func underSkippedDir(rel string) bool {
	for _, seg := range strings.Split(rel, "/") {
		if skippedDirNames[seg] {
			return true
		}
	}
	return false
}
