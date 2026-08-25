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
var hookNames = []string{"post-merge", "post-checkout", "post-rewrite"}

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
	return fmt.Sprintf("%s\n%q sync >/dev/null 2>&1 || true\n%s\n", hookBegin, exe, hookEnd), nil
}

func (e *Engine) installHooks() error {
	dir := e.hooksDir()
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
