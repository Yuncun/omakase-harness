package steer

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// The git hooks are how the layer survives git: after anything git does
// to the working copy, sync re-stamps it. Hooks live in the shared hooks
// directory so every worktree is covered; sync itself checks each
// checkout's own on/off state. A hook line must never break or slow the
// user's git: errors are swallowed, output goes nowhere.
// pre-commit is load-bearing for the no-push promise: it captures and
// unstages layer changes made since the last git event, so a routine
// add-all commit cannot carry them.
var hookNames = []string{"pre-commit", "post-merge", "post-checkout", "post-rewrite"}

const hookBegin = "# >>> omakase >>>"
const hookEnd = "# <<< omakase <<<"

func (e *Engine) hooksDir() string {
	// Respect core.hooksPath if the repo sets one.
	if out, err := e.Repo.git("config", "--get", "core.hooksPath"); err == nil && out != "" {
		if filepath.IsAbs(out) {
			return out
		}
		return filepath.Join(e.Repo.Root, out)
	}
	return filepath.Join(e.Repo.CommonDir, "hooks")
}

func (e *Engine) hookBlock() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	// POSIX single quotes: the only shell-safe literal quoting. %q would
	// leave $ and backticks live inside double quotes.
	quoted := "'" + strings.ReplaceAll(exe, "'", `'\''`) + "'"
	return fmt.Sprintf("%s\n%s sync >/dev/null 2>&1 || true\n%s\n", hookBegin, quoted, hookEnd), nil
}

// HooksPathError: the repo routes git hooks to a tracked in-repo
// directory; installing there would change team files.
type HooksPathError struct{ Dir string }

func (e *HooksPathError) Error() string { return "hooks directory is inside the repo: " + e.Dir }

func (e *Engine) installHooks() error {
	dir := e.hooksDir()
	if rel, err := filepath.Rel(e.Repo.Root, dir); err == nil &&
		!strings.HasPrefix(rel, "..") && !strings.HasPrefix(filepath.ToSlash(rel), ".git/") {
		if gd, err := filepath.Rel(e.Repo.GitDir, dir); err != nil || strings.HasPrefix(gd, "..") {
			return &HooksPathError{Dir: dir}
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	block, err := e.hookBlock()
	if err != nil {
		return err
	}
	for _, name := range hookNames {
		path := filepath.Join(dir, name)
		existing, _ := os.ReadFile(path)
		content := stripHookBlock(string(existing))
		if first, _, _ := strings.Cut(content, "\n"); strings.HasPrefix(first, "#!") &&
			!strings.Contains(first, "sh") {
			// A hook in another language can't take an appended sh line.
			return &HooksPathError{Dir: path}
		}
		if content == "" {
			content = "#!/bin/sh\n"
		}
		if !strings.HasSuffix(content, "\n") {
			content += "\n"
		}
		content += block
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			return err
		}
		// WriteFile keeps an existing file's mode; hooks must be runnable.
		if err := os.Chmod(path, 0o755); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) removeHooks() error {
	dir := e.hooksDir()
	for _, name := range hookNames {
		path := filepath.Join(dir, name)
		existing, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		content := stripHookBlock(string(existing))
		if strings.TrimSpace(content) == "#!/bin/sh" || strings.TrimSpace(content) == "" {
			os.Remove(path)
			continue
		}
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			return err
		}
	}
	return nil
}

func stripHookBlock(content string) string {
	var kept []string
	inBlock := false
	for _, l := range strings.Split(content, "\n") {
		switch {
		case strings.TrimSpace(l) == hookBegin:
			inBlock = true
		case strings.TrimSpace(l) == hookEnd:
			inBlock = false
		case !inBlock:
			kept = append(kept, l)
		}
	}
	out := strings.Join(kept, "\n")
	for strings.HasSuffix(out, "\n\n") {
		out = strings.TrimSuffix(out, "\n")
	}
	return out
}
