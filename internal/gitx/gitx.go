// Package gitx holds the small git subprocess shapes shared by the harness.
package gitx

import (
	"os/exec"
	"strings"
)

// Out runs git with dir as its working directory, equivalent to `git -C dir`;
// callers therefore pass command args without -C. Trailing newlines are trimmed.
func Out(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(out), "\n"), nil
}

// OutOr runs git with dir as its working directory and folds any error into "".
func OutOr(dir string, args ...string) string {
	out, err := Out(dir, args...)
	if err != nil {
		return ""
	}
	return out
}

// Quiet runs git with dir as its working directory and reports whether it exits
// successfully.
func Quiet(dir string, args ...string) bool {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	return cmd.Run() == nil
}

// SplitNUL splits raw git -z output and drops the trailing empty record. The
// reason for requesting -z belongs at each call site, where path fidelity
// matters.
func SplitNUL(out string) []string {
	var records []string
	for _, record := range strings.Split(out, "\x00") {
		if record != "" {
			records = append(records, record)
		}
	}
	return records
}

// Tracked reports whether rel is tracked in root. The caller chooses any
// pathspec spelling needed for its own matching rules.
func Tracked(root, rel string) bool {
	return Quiet(root, "ls-files", "--error-unmatch", "--", rel)
}
