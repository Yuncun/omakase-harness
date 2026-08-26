package steer

import (
	"bytes"
	"errors"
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

// ErrNotARepo: the directory is not inside a git working copy.
var ErrNotARepo = errors.New("not inside a git repository")

// OpenRepo resolves the working copy containing dir.
func OpenRepo(dir string) (*Repo, error) {
	r := &Repo{Root: dir}
	root, err := r.git("rev-parse", "--show-toplevel")
	if err != nil {
		return nil, ErrNotARepo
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

// headContent returns the committed content of a path in WORKTREE form
// (checkout filters like CRLF conversion applied, so it compares
// byte-for-byte against the file on disk), and whether the path exists
// in HEAD. A path that exists but cannot be read is an error — never
// silently "absent", because "absent" decisions delete files.
func (r *Repo) headContent(rel string) ([]byte, bool, error) {
	b, err := r.gitBytes("cat-file", "--filters", "--path="+rel, "HEAD:"+rel)
	if err == nil {
		return b, true, nil
	}
	// Absent, or a real failure? Membership check via ls-tree.
	out, lerr := r.git("ls-tree", "HEAD", "--", rel)
	if lerr != nil || strings.TrimSpace(out) == "" {
		return nil, false, nil
	}
	return nil, false, fmt.Errorf("cannot read the team's version of %s: %v", rel, err)
}

// headManagedFiles lists managed blob paths present in HEAD. Non-blob
// entries (submodule gitlinks) are excluded — a submodule's files are
// not this repo's to manage. Paths under skipped directories (vendor
// trees etc.) are excluded to match the disk walk exactly; a mismatch
// between the two enumerations reads as a user deletion, so both sides
// must use the same predicate.
func (r *Repo) headManagedFiles() ([]string, error) {
	out, err := r.git("ls-tree", "-r", "HEAD")
	if err != nil {
		if _, herr := r.git("rev-parse", "--verify", "HEAD"); herr != nil {
			// No commits yet: nothing is team-owned.
			return nil, nil
		}
		// HEAD exists but can't be listed: fail closed — an empty list
		// here would read every managed file as a user deletion.
		return nil, err
	}
	var files []string
	for _, line := range strings.Split(out, "\n") {
		// Format: <mode> <type> <oid>\t<path>
		tab := strings.IndexByte(line, '\t')
		if tab < 0 {
			continue
		}
		meta, path := line[:tab], line[tab+1:]
		if !strings.Contains(meta, " blob ") {
			continue
		}
		if Managed(path) && !underSkippedDir(path) {
			files = append(files, path)
		}
	}
	return files, nil
}

// hasUnmergedEntries reports whether the index holds conflict entries
// (a merge or rebase is waiting on the user).
func (r *Repo) hasUnmergedEntries() bool {
	out, err := r.git("ls-files", "-u")
	return err == nil && strings.TrimSpace(out) != ""
}

// stagedPaths returns paths whose index entry differs from HEAD.
func (r *Repo) stagedPaths() map[string]bool {
	out, err := r.git("diff", "--cached", "--name-only")
	staged := map[string]bool{}
	if err != nil {
		return staged
	}
	for _, line := range strings.Split(out, "\n") {
		if line != "" {
			staged[line] = true
		}
	}
	return staged
}

// unstage resets the index entry for a path back to HEAD.
func (r *Repo) unstage(rel string) error {
	_, err := r.git("reset", "-q", "HEAD", "--", rel)
	return err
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
