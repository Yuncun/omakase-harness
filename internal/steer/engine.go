package steer

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Engine binds one working copy to its store and implements the one
// operation the product is: stamp the personal layer on, or lift it off.
type Engine struct {
	Repo  *Repo
	Store *Store
}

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

func (e *Engine) IsOn() bool { return e.Store.State.Checkouts[e.Repo.Root] }

// On turns the layer on for this working copy: first time also sets up
// hooks. Any uncommitted steering-file changes present at this moment
// become part of your layer.
func (e *Engine) On() error {
	if err := e.installHooks(); err != nil {
		return err
	}
	e.Store.State.Checkouts[e.Repo.Root] = true
	if err := e.captureMode(true, false); err != nil {
		return err
	}
	if err := e.stamp(); err != nil {
		return err
	}
	return e.Store.Save()
}

// Off lifts the layer: the working copy becomes exactly what the team
// shipped. Your files are safe in the store.
func (e *Engine) Off() error {
	if e.IsOn() {
		if err := e.captureMode(false, true); err != nil {
			return err
		}
	}
	if err := e.unstamp(); err != nil {
		return err
	}
	e.Store.State.Checkouts[e.Repo.Root] = false
	// The exclude block lives in the shared .git and covers every
	// worktree: it stays as long as any checkout is still on.
	if e.anyCheckoutOn() {
		if err := e.writeExcludeBlock(e.excludeLines()); err != nil {
			return err
		}
	} else if err := e.writeExcludeBlock(nil); err != nil {
		return err
	}
	return e.Store.Save()
}

func (e *Engine) anyCheckoutOn() bool {
	for _, on := range e.Store.State.Checkouts {
		if on {
			return true
		}
	}
	return false
}

func (e *Engine) excludeLines() []string {
	var lines []string
	for rel := range e.Store.State.Files {
		lines = append(lines, "/"+rel)
	}
	return lines
}

// Forget is the uninstall path: off, hooks removed, store slot deleted.
func (e *Engine) Forget() error {
	for root, on := range e.Store.State.Checkouts {
		if on && root != e.Repo.Root {
			return fmt.Errorf("omakase is still on in %s — turn it off there first", root)
		}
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
	return os.RemoveAll(e.Store.Dir)
}

// Sync is what the git hooks call after pull/checkout/rebase: re-run
// capture+stamp if this checkout is on. Silent; must never break git.
func (e *Engine) Sync() error {
	if !e.IsOn() {
		return nil
	}
	if err := e.captureMode(false, false); err != nil {
		return err
	}
	if err := e.stamp(); err != nil {
		return err
	}
	return e.Store.Save()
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
func (e *Engine) captureMode(turningOn, forgetOnRevert bool) error {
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
		head, inHead, _ := e.Repo.headContent(rel)
		entry := e.Store.State.Files[rel]
		switch {
		case !inHead:
			// The team has no version: this is your file.
			if entry == nil {
				e.Store.State.Files[rel] = &FileEntry{Kind: KindAdded}
			}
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
				// off: nothing left to keep.
				e.Repo.setSkipWorktree(rel, false)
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
			case entry.Kind == KindAdded:
				// The team now ships a file at a path you had added:
				// your file stays in effect, tracked as an edit of theirs.
				if err := e.beginEdit(rel, disk, head); err != nil {
					return err
				}
				e.Store.SetNotice(rel, "the team now has its own "+rel+"; your version is in effect")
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
	e.Store.State.Files[rel] = &FileEntry{Kind: KindEdited}
	return e.Repo.setSkipWorktree(rel, true)
}

// ---- stamp: write the layer onto the working copy ----

// stamp makes the working copy equal to the team state plus your layer.
// Idempotent; safe to re-run after any git operation.
func (e *Engine) stamp() error {
	if err := e.writeExcludeBlock(e.excludeLines()); err != nil {
		return err
	}
	for rel, entry := range e.Store.State.Files {
		abs := filepath.Join(e.Repo.Root, filepath.FromSlash(rel))
		switch entry.Kind {
		case KindAdded:
			ours, err := os.ReadFile(e.Store.OursPath(rel))
			if err != nil {
				return err
			}
			if head, inHead, _ := e.Repo.headContent(rel); inHead {
				// The team now ships a file at a path you had added:
				// yours stays in effect, tracked as an edit of theirs.
				if err := e.Store.WriteBase(rel, head); err != nil {
					return err
				}
				entry.Kind = KindEdited
				e.Store.SetNotice(rel, "the team now has its own "+rel+"; your version is in effect")
				if err := e.stampEdit(rel, abs); err != nil {
					return err
				}
				continue
			}
			disk, derr := os.ReadFile(abs)
			if derr != nil || !bytes.Equal(disk, ours) {
				if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
					return err
				}
				if err := os.WriteFile(abs, ours, 0o644); err != nil {
					return err
				}
			}
		case KindDeleted:
			if e.Repo.isTracked(rel) {
				if err := e.Repo.setSkipWorktree(rel, true); err != nil {
					return err
				}
			}
			if _, err := os.Stat(abs); err == nil {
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

func (e *Engine) stampEdit(rel, abs string) error {
	ours, err := os.ReadFile(e.Store.OursPath(rel))
	if err != nil {
		return err
	}
	head, inHead, _ := e.Repo.headContent(rel)
	if !inHead {
		// This branch has no team version: your file simply stands,
		// covered by the exclude block.
		return e.ensureDisk(abs, ours)
	}
	if e.Repo.isTracked(rel) {
		if err := e.Repo.setSkipWorktree(rel, true); err != nil {
			return err
		}
	}
	base, err := os.ReadFile(e.Store.BasePath(rel))
	if err != nil {
		return err
	}
	if bytes.Equal(head, base) {
		return e.ensureDisk(abs, ours)
	}
	// The team moved the file since you edited it: carry your change
	// onto their new version.
	merged, conflict, err := merge3(base, ours, head)
	if err != nil {
		return err
	}
	if conflict {
		e.Store.SetNotice(rel, "the team changed "+rel+", which you also changed, in the same place — your version is in effect; edit the file to take their change in")
		return e.ensureDisk(abs, ours)
	}
	if err := e.Store.WriteOurs(rel, merged); err != nil {
		return err
	}
	if err := e.Store.WriteBase(rel, head); err != nil {
		return err
	}
	e.Store.SetNotice(rel, "")
	return e.ensureDisk(abs, merged)
}

func (e *Engine) ensureDisk(abs string, content []byte) error {
	disk, err := os.ReadFile(abs)
	if err == nil && bytes.Equal(disk, content) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	return os.WriteFile(abs, content, 0o644)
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

// diskManagedFiles walks the working copy for managed paths. The walk is
// bounded: managed directory prefixes, plus a full-tree walk only for
// basename patterns, skipping .git and common heavy directories.
func (e *Engine) diskManagedFiles() ([]string, error) {
	var files []string
	root := e.Repo.Root
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "vendor", "target", "dist", "build":
				if rel != "." {
					return filepath.SkipDir
				}
			}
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
	if ee, ok := runErr.(*exec.ExitError); ok && ee.ExitCode() > 0 && ee.ExitCode() < 128 {
		return nil, true, nil // conflicts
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
