package steer

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// Engine binds one working copy to its store and implements the one
// operation the product is: stamp the personal layer on, or lift it off.
type Engine struct {
	Repo  *Repo
	Store *Store
}

// StillOnError: uninstall refused because another working copy of this
// repo still has omakase on.
type StillOnError struct{ Root string }

func (e *StillOnError) Error() string { return "omakase is still on in " + e.Root }

// OpInProgressError: the repo is mid-merge/rebase; omakase waits.
type OpInProgressError struct{}

func (e *OpInProgressError) Error() string { return "a merge or rebase is in progress" }

func NewEngine(dir string) (*Engine, error) {
	r, err := OpenRepo(dir)
	if err != nil {
		return nil, err
	}
	s, err := OpenStore(r)
	if err != nil {
		return nil, err
	}
	return &Engine{Repo: r, Store: s}, nil
}

// inOperation reports whether git is mid-merge/rebase/cherry-pick in
// this working copy: capture must not read those transient states.
func (e *Engine) inOperation() bool {
	for _, marker := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-apply", "rebase-merge"} {
		if _, err := os.Stat(filepath.Join(e.Repo.GitDir, marker)); err == nil {
			return true
		}
	}
	return e.Repo.hasUnmergedEntries()
}

// The ON marker lives in this working copy's own .git dir: renaming or
// removing the working copy takes its marker with it, so the record can
// never point at checkouts that no longer exist.
func onMarker(gitDir string) string { return filepath.Join(gitDir, "omakase-on") }

func (e *Engine) IsOn() bool {
	_, err := os.Stat(onMarker(e.Repo.GitDir))
	return err == nil
}

// otherCheckoutsOn lists the OTHER working copies of this repo that are
// on: the main checkout's marker sits in the common dir, each linked
// worktree's in common/worktrees/<name>/.
func (e *Engine) otherCheckoutsOn() []string {
	var on []string
	candidates := []string{e.Repo.CommonDir}
	if entries, err := os.ReadDir(filepath.Join(e.Repo.CommonDir, "worktrees")); err == nil {
		for _, en := range entries {
			if en.IsDir() {
				candidates = append(candidates, filepath.Join(e.Repo.CommonDir, "worktrees", en.Name()))
			}
		}
	}
	for _, gd := range candidates {
		if gd == e.Repo.GitDir {
			continue
		}
		if _, err := os.Stat(onMarker(gd)); err == nil {
			on = append(on, worktreeRootOf(gd))
		}
	}
	return on
}

// worktreeRootOf resolves a git dir back to its working copy root, for
// messages only; falls back to the git dir path.
func worktreeRootOf(gd string) string {
	if filepath.Base(gd) == ".git" {
		return filepath.Dir(gd)
	}
	if b, err := os.ReadFile(filepath.Join(gd, "gitdir")); err == nil {
		p := strings.TrimSpace(string(b)) // path of the worktree's .git file
		return filepath.Dir(p)
	}
	return gd
}

// On turns the layer on for this working copy: first time also sets up
// hooks. Any uncommitted steering-file changes present at this moment
// become part of your layer.
func (e *Engine) On() error {
	if e.inOperation() {
		return &OpInProgressError{}
	}
	unlock, err := e.Store.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	if err := e.installHooks(); err != nil {
		return err
	}
	if err := os.WriteFile(onMarker(e.Repo.GitDir), []byte{}, 0o644); err != nil {
		return err
	}
	if err := e.Store.WritePointer(e.Repo); err != nil {
		return err
	}
	// Record intent before mutating the repo, so a failure mid-way
	// leaves a record that explains the state.
	if err := e.Store.Save(); err != nil {
		return err
	}
	if err := e.captureMode(capOn); err != nil {
		return err
	}
	if err := e.stamp(); err != nil {
		return err
	}
	if err := e.unstageLayer(); err != nil {
		return err
	}
	return e.Store.Save()
}

// Off lifts the layer: the working copy becomes exactly what the team
// shipped. Your files are safe in the store.
func (e *Engine) Off() error {
	if !e.IsOn() {
		// Already off: doing the restore again would overwrite ordinary
		// uncommitted git work with HEAD content. Nothing to do.
		return nil
	}
	unlock, err := e.Store.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	if err := e.captureMode(capOff); err != nil {
		return err
	}
	if err := e.unstamp(); err != nil {
		return err
	}
	if err := os.Remove(onMarker(e.Repo.GitDir)); err != nil {
		return err
	}
	// The exclude block lives in the shared .git and covers every
	// worktree: it stays as long as any checkout is still on.
	if len(e.otherCheckoutsOn()) > 0 {
		if err := e.writeExcludeBlock(e.excludeLines()); err != nil {
			return err
		}
	} else if err := e.writeExcludeBlock(nil); err != nil {
		return err
	}
	return e.Store.Save()
}

func (e *Engine) excludeLines() []string {
	var lines []string
	for rel := range e.Store.State.Files {
		lines = append(lines, "/"+escapeExcludePath(rel))
	}
	sort.Strings(lines)
	return lines
}

// escapeExcludePath makes a literal path safe as a gitignore pattern:
// pattern metacharacters are escaped, trailing spaces preserved. The
// leading "/" the caller adds keeps ! and # from being pattern-initial.
func escapeExcludePath(rel string) string {
	var b strings.Builder
	for _, r := range rel {
		switch r {
		case '\\', '[', ']', '*', '?':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	out := b.String()
	trimmed := strings.TrimRight(out, " ")
	if n := len(out) - len(trimmed); n > 0 {
		out = trimmed + strings.Repeat("\\ ", n)
	}
	return out
}

// Forget is the uninstall path: off, hooks removed, store slot deleted.
func (e *Engine) Forget() error {
	if others := e.otherCheckoutsOn(); len(others) > 0 {
		return &StillOnError{Root: others[0]}
	}
	if err := e.Off(); err != nil {
		return err
	}
	if err := e.removeHooks(); err != nil {
		return err
	}
	if err := e.writeExcludeBlock(nil); err != nil {
		return err
	}
	os.Remove(onMarker(e.Repo.GitDir))
	os.Remove(pointerFile(e.Repo))
	return os.RemoveAll(e.Store.Dir)
}

// Sync is what the git hooks call after pull/checkout/rebase: re-run
// capture+stamp if this checkout is on. Silent; must never break git.
func (e *Engine) Sync() error {
	if !e.IsOn() {
		return nil
	}
	if e.inOperation() {
		// Mid-merge/rebase states are transient and partly git's,
		// not the user's; the completing event re-fires a hook.
		return nil
	}
	unlock, err := e.Store.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	if err := e.captureMode(capSync); err != nil {
		return err
	}
	if err := e.stamp(); err != nil {
		return err
	}
	if err := e.unstageLayer(); err != nil {
		return err
	}
	return e.Store.Save()
}

// unstageLayer resets index entries for layer paths back to HEAD, so a
// `git add -A` that ran before omakase noticed the change cannot carry
// a layer file into a commit. The pre-commit hook runs sync, which
// makes this the last line of the no-push promise.
func (e *Engine) unstageLayer() error {
	if _, err := e.Repo.git("rev-parse", "--verify", "HEAD"); err != nil {
		return nil // no commits yet: nothing staged against HEAD
	}
	staged := e.Repo.stagedPaths()
	for _, rel := range e.sortedLayerPaths() {
		if !staged[rel] {
			continue
		}
		if err := e.Repo.unstage(rel); err != nil {
			return err
		}
		// Reset rebuilt the index entry; put the flag back for team files.
		if e.Repo.isTracked(rel) {
			if err := e.Repo.setSkipWorktree(rel, true); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *Engine) sortedLayerPaths() []string {
	paths := make([]string, 0, len(e.Store.State.Files))
	for rel := range e.Store.State.Files {
		paths = append(paths, rel)
	}
	sort.Strings(paths)
	return paths
}

// ---- capture: read the working copy into the store ----

// capture records what the user changed under managed paths. It runs
// before stamp so deliberate changes are saved before the layer is
// re-applied.
//
// The one dangerous misreading capture must avoid: a layered file whose
// disk content matches the team's. When the USER made that happen (they
// put the team's content back, then ran off) it means "I give this file
// up" and the entry is dropped. But git makes the same disk state on
// its own — a checkout clobbering an ignored personal file, the OFF
// state itself — and then dropping the entry would silently destroy the
// user's only copy. So only Off() may treat it as a revert
// (forgetOnRevert); hook syncs and On() never do — stamp simply puts
// the stored version back.
// captureContext names who made the disk look the way it does.
type captureContext int

const (
	capSync captureContext = iota // a git event; disk states may be git-made
	capOn                         // turning on; disk shows the off state
	capOff                        // turning off; the user's explicit moment
)

func (e *Engine) captureMode(ctx captureContext) error {
	turningOn := ctx == capOn
	forgetOnRevert := ctx == capOff
	headFiles, err := e.Repo.headManagedFiles()
	if err != nil {
		return err
	}
	inHeadSet := map[string]bool{}
	for _, f := range headFiles {
		inHeadSet[f] = true
	}
	diskFiles, err := e.diskManagedFiles()
	if err != nil {
		return err
	}
	onDisk := map[string]bool{}
	for _, f := range diskFiles {
		onDisk[f] = true
	}

	for _, rel := range diskFiles {
		disk, err := os.ReadFile(filepath.Join(e.Repo.Root, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		head, inHead, herr := e.Repo.headContent(rel)
		if herr != nil {
			return herr
		}
		entry := e.Store.State.Files[rel]
		switch {
		case !inHead:
			// The team has no version: this is your file.
			if entry == nil {
				entry = &FileEntry{Kind: KindAdded}
				e.Store.State.Files[rel] = entry
			}
			entry.Mode = e.diskMode(rel)
			if err := e.Store.WriteOurs(rel, disk); err != nil {
				return err
			}
		case bytes.Equal(disk, head):
			switch {
			case entry == nil:
				// Unchanged team file: not yours.
			case entry.Kind == KindEdited, entry.Kind == KindAdded:
				if !forgetOnRevert {
					// Git (or the off state) can produce team content
					// here on its own — a checkout clobbering an ignored
					// personal file, unstamp itself. Only Off() reads it
					// as the user giving the file up; otherwise stamp
					// re-applies yours.
					break
				}
				// The user put the team's content back and is turning
				// off: nothing left to keep. The bit must clear before
				// the record drops — a hidden file with no record is
				// unfindable.
				if err := e.Repo.setSkipWorktree(rel, false); err != nil {
					return err
				}
				e.Store.Forget(rel)
			case entry.Kind == KindDeleted:
				// The file is back and identical to the team's. That is
				// what a pull resurrection looks like, so the deletion
				// stands; stamp will remove the file again. (To truly
				// bring a file back: turn off, or recreate it with your
				// own content, which makes it an edit.)
			}
		default: // disk differs from head
			switch {
			case entry == nil:
				if err := e.beginEdit(rel, disk, head); err != nil {
					return err
				}
			case entry.Kind == KindEdited:
				if err := e.Store.WriteOurs(rel, disk); err != nil {
					return err
				}
				// Editing the file after a conflict notice counts as
				// resolving it: your new version was written knowing the
				// team's change, so the team's current state becomes the
				// new base and the notice clears.
				if entry.ConflictHash != "" && contentHash(disk) != entry.ConflictHash {
					if err := e.Store.WriteBase(rel, head); err != nil {
						return err
					}
					entry.ConflictHash = ""
					e.Store.SetNotice(rel, "")
				}
			case entry.Kind == KindAdded:
				// The team now ships a file at a path you had added:
				// your file stays in effect, tracked as an edit of theirs.
				if err := e.beginEdit(rel, disk, head); err != nil {
					return err
				}
				e.Store.SetNotice(rel, NoticeTeamTookPath)
			case entry.Kind == KindDeleted:
				// You recreated a deleted file with your own content.
				if err := e.beginEdit(rel, disk, head); err != nil {
					return err
				}
			}
		}
	}

	// Managed team files that are not on disk: deletions.
	for _, rel := range headFiles {
		if onDisk[rel] {
			continue
		}
		entry := e.Store.State.Files[rel]
		if entry == nil || entry.Kind != KindDeleted {
			if entry != nil {
				// An edited file you then deleted: the deletion is the
				// current fact; your stored version goes with it.
				e.Store.Forget(rel)
			}
			e.Store.State.Files[rel] = &FileEntry{Kind: KindDeleted}
		}
		if err := e.Repo.setSkipWorktree(rel, true); err != nil {
			return err
		}
	}

	// Layer entries whose path is gone from both disk and HEAD. When
	// turning on this is the normal off-state for added files (unstamp
	// took them off disk), so nothing may be forgotten then.
	for rel, entry := range e.Store.State.Files {
		if turningOn || onDisk[rel] || inHeadSet[rel] {
			continue
		}
		switch entry.Kind {
		case KindAdded:
			// You deleted your own file: drop it from the layer.
			e.Store.Forget(rel)
		case KindEdited:
			// You deleted a file this branch doesn't even track: keep it
			// recorded as deleted so branches that do track it stay clean.
			e.Store.Forget(rel)
			e.Store.State.Files[rel] = &FileEntry{Kind: KindDeleted}
		case KindDeleted:
			// Deliberately kept. "Gone from disk and HEAD" cannot tell
			// "the team also deleted it" (entry is stale) from "this
			// branch never had it" (dropping the entry would un-delete
			// the file on branches that do). A stale deletion entry
			// costs a wrong count in status; the other mistake loses a
			// deletion. Known cosmetic wart.
		}
	}
	return nil
}

func (e *Engine) beginEdit(rel string, disk, head []byte) error {
	if err := e.Store.WriteBase(rel, head); err != nil {
		return err
	}
	if err := e.Store.WriteOurs(rel, disk); err != nil {
		return err
	}
	e.Store.State.Files[rel] = &FileEntry{Kind: KindEdited, Mode: e.diskMode(rel)}
	return e.Repo.setSkipWorktree(rel, true)
}

// diskMode reads a file's permission bits for preservation across
// off/on (the exec bit on hook scripts above all).
func (e *Engine) diskMode(rel string) uint32 {
	info, err := os.Stat(filepath.Join(e.Repo.Root, filepath.FromSlash(rel)))
	if err != nil {
		return 0
	}
	return uint32(info.Mode().Perm())
}

// ---- stamp: write the layer onto the working copy ----

// stamp makes the working copy equal to the team state plus your layer.
// Idempotent; safe to re-run after any git operation.
func (e *Engine) stamp() error {
	if err := e.writeExcludeBlock(e.excludeLines()); err != nil {
		return err
	}
	var errs []error
	for _, rel := range e.sortedLayerPaths() {
		if err := e.stampOne(rel); err != nil {
			// One bad file must not stop the rest of the layer from
			// applying; collect and report.
			errs = append(errs, fmt.Errorf("%s: %w", rel, err))
		}
	}
	return errors.Join(errs...)
}

func entryMode(entry *FileEntry) uint32 {
	if entry == nil {
		return 0
	}
	return entry.Mode
}

func (e *Engine) stampOne(rel string) error {
	entry := e.Store.State.Files[rel]
	// A layer entry whose stored copy is gone (hand-deleted store,
	// interrupted write) cannot be applied: drop it cleanly and say so,
	// instead of failing the whole stamp with a raw file error.
	if entry.Kind == KindAdded || entry.Kind == KindEdited {
		if _, err := os.Stat(e.Store.OursPath(rel)); err != nil {
			if entry.Kind == KindEdited && e.Repo.isTracked(rel) {
				if err := e.Repo.setSkipWorktree(rel, false); err != nil {
					return err
				}
				if err := e.Repo.restoreFromHead(rel); err != nil {
					return err
				}
			}
			e.Store.Forget(rel)
			e.Store.SetNotice(rel, NoticeStoreBroken)
			return nil
		}
	}
	{
		abs := filepath.Join(e.Repo.Root, filepath.FromSlash(rel))
		switch entry.Kind {
		case KindAdded:
			ours, err := os.ReadFile(e.Store.OursPath(rel))
			if err != nil {
				return err
			}
			if head, inHead, herr := e.Repo.headContent(rel); herr != nil {
				return herr
			} else if inHead {
				// The team now ships a file at a path you had added:
				// yours stays in effect, tracked as an edit of theirs.
				if err := e.Store.WriteBase(rel, head); err != nil {
					return err
				}
				entry.Kind = KindEdited
				e.Store.SetNotice(rel, NoticeTeamTookPath)
				return e.stampEdit(rel, abs)
			}
			if err := e.ensureDisk(abs, ours, entry.Mode); err != nil {
				return err
			}
		case KindDeleted:
			if e.Repo.isTracked(rel) {
				if err := e.Repo.setSkipWorktree(rel, true); err != nil {
					return err
				}
			}
			// exactFileOnDisk guards case-insensitive filesystems: on
			// macOS a stat of AGENTS.md also hits a renamed Agents.md,
			// and removing that would destroy a file that was never
			// captured.
			if exactFileOnDisk(abs) {
				if err := os.Remove(abs); err != nil {
					return err
				}
				e.pruneEmptyDirs(filepath.Dir(abs))
			}
		case KindEdited:
			if err := e.stampEdit(rel, abs); err != nil {
				return err
			}
		}
	}
	return nil
}

// exactFileOnDisk reports whether a file with exactly this name (case
// included) exists.
func exactFileOnDisk(abs string) bool {
	entries, err := os.ReadDir(filepath.Dir(abs))
	if err != nil {
		return false
	}
	name := filepath.Base(abs)
	for _, en := range entries {
		if en.Name() == name && !en.IsDir() {
			return true
		}
	}
	return false
}

func (e *Engine) stampEdit(rel, abs string) error {
	entry := e.Store.State.Files[rel]
	ours, err := os.ReadFile(e.Store.OursPath(rel))
	if err != nil {
		return err
	}
	head, inHead, herr := e.Repo.headContent(rel)
	if herr != nil {
		return herr
	}
	if !inHead {
		// This branch has no team version: your file simply stands,
		// covered by the exclude block.
		return e.ensureDisk(abs, ours, entryMode(entry))
	}
	if e.Repo.isTracked(rel) {
		if err := e.Repo.setSkipWorktree(rel, true); err != nil {
			return err
		}
	}
	if bytes.Equal(ours, head) {
		// Your version and the team's are now the same bytes: whatever
		// stood between you is over. Adopt their state as the new base
		// and clear any conflict.
		if err := e.Store.WriteBase(rel, head); err != nil {
			return err
		}
		if entry != nil {
			entry.ConflictHash = ""
		}
		e.Store.SetNotice(rel, "")
		return e.ensureDisk(abs, ours, entryMode(entry))
	}
	base, err := os.ReadFile(e.Store.BasePath(rel))
	if err != nil {
		return err
	}
	if bytes.Equal(head, base) {
		return e.ensureDisk(abs, ours, entryMode(entry))
	}
	// The team moved the file since you edited it: carry your change
	// onto their new version.
	merged, conflict, err := merge3(base, ours, head)
	if err != nil {
		return err
	}
	if conflict {
		if entry != nil && entry.ConflictHash == "" {
			entry.ConflictHash = contentHash(ours)
		}
		e.Store.SetNotice(rel, NoticeConflict)
		return e.ensureDisk(abs, ours, entryMode(entry))
	}
	if err := e.Store.WriteOurs(rel, merged); err != nil {
		return err
	}
	if err := e.Store.WriteBase(rel, head); err != nil {
		return err
	}
	if entry != nil {
		entry.ConflictHash = ""
	}
	e.Store.SetNotice(rel, "")
	return e.ensureDisk(abs, merged, entryMode(entry))
}

func contentHash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

func (e *Engine) ensureDisk(abs string, content []byte, mode uint32) error {
	perm := os.FileMode(0o644)
	if mode != 0 {
		perm = os.FileMode(mode)
	}
	disk, err := os.ReadFile(abs)
	if err == nil && bytes.Equal(disk, content) {
		if info, serr := os.Stat(abs); serr == nil && info.Mode().Perm() != perm {
			return os.Chmod(abs, perm)
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(abs, content, perm); err != nil {
		return err
	}
	// WriteFile applies perm only on create, and through umask.
	return os.Chmod(abs, perm)
}

// ---- unstamp: restore the pure team state ----

func (e *Engine) unstamp() error {
	for rel, entry := range e.Store.State.Files {
		abs := filepath.Join(e.Repo.Root, filepath.FromSlash(rel))
		switch entry.Kind {
		case KindAdded:
			if _, err := os.Stat(abs); err == nil {
				if err := os.Remove(abs); err != nil {
					return err
				}
				e.pruneEmptyDirs(filepath.Dir(abs))
			}
		case KindEdited, KindDeleted:
			if e.Repo.isTracked(rel) {
				if err := e.Repo.setSkipWorktree(rel, false); err != nil {
					return err
				}
				if err := e.Repo.restoreFromHead(rel); err != nil {
					return err
				}
			} else if _, err := os.Stat(abs); err == nil {
				// Not a team file on this branch: your copy comes off.
				if err := os.Remove(abs); err != nil {
					return err
				}
				e.pruneEmptyDirs(filepath.Dir(abs))
			}
		}
	}
	return nil
}

// ---- helpers ----

// diskManagedFiles walks the whole working copy for managed paths,
// skipping .git, the shared skip set (matching headManagedFiles — a
// one-sided skip reads as a deletion), submodule roots (their files
// belong to another repo), and symlinks (managing a link would write
// through it to a target possibly outside the repo).
func (e *Engine) diskManagedFiles() ([]string, error) {
	var files []string
	root := e.Repo.Root
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil || rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if d.Name() == ".git" || skippedDirNames[d.Name()] {
				return filepath.SkipDir
			}
			if _, serr := os.Stat(filepath.Join(p, ".git")); serr == nil {
				return filepath.SkipDir // submodule
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if Managed(rel) {
			files = append(files, rel)
		}
		return nil
	})
	return files, err
}

func (e *Engine) pruneEmptyDirs(dir string) {
	root := filepath.Clean(e.Repo.Root)
	for {
		dir = filepath.Clean(dir)
		if dir == root || len(dir) <= len(root) {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) > 0 {
			return
		}
		if os.Remove(dir) != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}

// merge3 runs a 3-way merge (ours carried onto theirs, from base).
func merge3(base, ours, theirs []byte) (merged []byte, conflict bool, err error) {
	dir, err := os.MkdirTemp("", "omakase-merge")
	if err != nil {
		return nil, false, err
	}
	defer os.RemoveAll(dir)
	bp, op, tp := filepath.Join(dir, "base"), filepath.Join(dir, "ours"), filepath.Join(dir, "theirs")
	for p, c := range map[string][]byte{bp: base, op: ours, tp: theirs} {
		if err := os.WriteFile(p, c, 0o600); err != nil {
			return nil, false, err
		}
	}
	cmd := exec.Command("git", "merge-file", "-p", "--diff3", op, bp, tp)
	var out bytes.Buffer
	cmd.Stdout = &out
	runErr := cmd.Run()
	if runErr == nil {
		return out.Bytes(), false, nil
	}
	if _, ok := runErr.(*exec.ExitError); ok {
		// Conflicting lines, or content git cannot merge at all
		// (binary files exit 255). Either way the outcome is the same:
		// yours stands and a notice explains.
		return nil, true, nil
	}
	return nil, false, fmt.Errorf("merge failed: %v", runErr)
}

// ---- exclude block ----

const excludeBegin = "# >>> omakase >>>"
const excludeEnd = "# <<< omakase <<<"

// writeExcludeBlock maintains a marker-fenced block in the repo's
// personal ignore file (.git/info/exclude — never committed, never
// pushed). nil or empty lines removes the block.
func (e *Engine) writeExcludeBlock(lines []string) error {
	path := filepath.Join(e.Repo.CommonDir, "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	existing, _ := os.ReadFile(path)
	var kept []string
	inBlock := false
	for _, l := range strings.Split(string(existing), "\n") {
		switch {
		case strings.TrimSpace(l) == excludeBegin:
			inBlock = true
		case strings.TrimSpace(l) == excludeEnd:
			inBlock = false
		case !inBlock:
			kept = append(kept, l)
		}
	}
	for len(kept) > 0 && strings.TrimSpace(kept[len(kept)-1]) == "" {
		kept = kept[:len(kept)-1]
	}
	if len(lines) > 0 {
		kept = append(kept, "", excludeBegin)
		kept = append(kept, lines...)
		kept = append(kept, excludeEnd)
	}
	content := strings.Join(kept, "\n")
	if content != "" {
		content += "\n"
	}
	return os.WriteFile(path, []byte(content), 0o644)
}
