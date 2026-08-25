package steer

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// Repo describes one working copy (a clone or a worktree).
type Repo struct {
	Root      string // top level of this working copy
	GitDir    string // .git dir for this working copy (worktrees differ)
	CommonDir string // shared .git dir across worktrees
}

// reentryGuard marks git commands omakase itself runs, so the hooks
// those commands fire do not start a second, conflicting sync.
const reentryGuard = "OMAKASE_INTERNAL"

// InternalCall reports whether this process was started by a git hook
// that omakase's own git command triggered.
func InternalCall() bool { return os.Getenv(reentryGuard) != "" }

// git runs a git command in the repo and returns stdout with the
// trailing newline trimmed.
func (r *Repo) git(args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", r.Root}, args...)...)
	cmd.Env = append(os.Environ(), reentryGuard+"=1")
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimRight(out.String(), "\n"), nil
}

// gitBytes is git() for content that may not be text.
func (r *Repo) gitBytes(args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"-C", r.Root}, args...)...)
	cmd.Env = append(os.Environ(), reentryGuard+"=1")
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return out.Bytes(), nil
}

// OpenRepo resolves the working copy containing dir.
func OpenRepo(dir string) (*Repo, error) {
	r := &Repo{Root: dir}
	root, err := r.git("rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("not inside a git repository")
	}
	r.Root = root
	gitDir, err := r.git("rev-parse", "--absolute-git-dir")
	if err != nil {
		return nil, err
	}
	commonDir, err := r.git("rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	r.GitDir = gitDir
	r.CommonDir = commonDir
	return r, nil
}

// headContent returns the committed content of a path, and whether the
// path exists in HEAD at all.
func (r *Repo) headContent(rel string) ([]byte, bool, error) {
	b, err := r.gitBytes("cat-file", "-p", "HEAD:"+rel)
	if err != nil {
		// Distinguish "not in HEAD" from real failures cheaply: cat-file
		// errors for missing paths; a repo with no commits errors too.
		return nil, false, nil
	}
	return b, true, nil
}

// headManagedFiles lists managed paths present in HEAD.
func (r *Repo) headManagedFiles() ([]string, error) {
	out, err := r.git("ls-tree", "-r", "--name-only", "HEAD")
	if err != nil {
		// No commits yet: nothing is team-owned.
		return nil, nil
	}
	var files []string
	for _, line := range strings.Split(out, "\n") {
		if line != "" && Managed(line) {
			files = append(files, line)
		}
	}
	return files, nil
}

// setSkipWorktree flips the skip-worktree bit for a tracked path.
func (r *Repo) setSkipWorktree(rel string, on bool) error {
	flag := "--skip-worktree"
	if !on {
		flag = "--no-skip-worktree"
	}
	_, err := r.git("update-index", flag, "--", rel)
	return err
}

// isTracked reports whether the path has an index entry.
func (r *Repo) isTracked(rel string) bool {
	_, err := r.git("ls-files", "--error-unmatch", "--", rel)
	return err == nil
}

// restoreFromHead puts the committed version of a path back on disk.
func (r *Repo) restoreFromHead(rel string) error {
	_, err := r.git("checkout", "HEAD", "--", rel)
	return err
}
