package steer

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// FileKind classifies one entry of the personal layer.
type FileKind string

const (
	KindAdded   FileKind = "added"   // your file; the team has no version
	KindEdited  FileKind = "edited"  // team file, your version differs
	KindDeleted FileKind = "deleted" // team file you removed
)

// FileEntry is the bookkeeping for one managed path.
type FileEntry struct {
	Kind FileKind `json:"kind"`
	// Mode preserves the file's permission bits (exec bit above all —
	// hook scripts must stay runnable across off/on).
	Mode uint32 `json:"mode,omitempty"`
	// ConflictHash is set while a merge conflict stands: the hash of
	// your version at the moment the conflict was noticed. When your
	// file changes from that, you are considered to have resolved it.
	ConflictHash string `json:"conflictHash,omitempty"`
}

// NoticeCode names a situation; the command layer owns the wording.
type NoticeCode string

const (
	NoticeConflict     NoticeCode = "conflict"       // team changed the same lines you changed
	NoticeTeamTookPath NoticeCode = "team-took-path" // team now ships a file where yours lives
	NoticeStoreBroken  NoticeCode = "store-broken"   // stored copy went missing; entry dropped
)

// Notice is a fact surfaced by status; rendering happens in cmd.
type Notice struct {
	Path string     `json:"path"`
	Code NoticeCode `json:"code"`
}

// State is the persisted store record (omakase.json). Which checkouts
// are ON is not recorded here: each working copy carries its own marker
// file inside its .git dir, so renames and removals of working copies
// can never desynchronize the record.
type State struct {
	Version int                   `json:"version"`
	RepoID  string                `json:"repoId"` // identity string the store dir was derived from
	Files   map[string]*FileEntry `json:"files"`  // repo-relative path -> entry
	Notices []Notice              `json:"notices,omitempty"`
}

// Store is one repo's slot under ~/.omakase/repos/.
type Store struct {
	Dir   string // .../repos/<slug>-<hash>
	State *State
}

func (s *Store) OursDir() string { return filepath.Join(s.Dir, "ours") }
func (s *Store) BaseDir() string { return filepath.Join(s.Dir, "base") }
func (s *Store) OursPath(rel string) string {
	return filepath.Join(s.OursDir(), filepath.FromSlash(rel))
}
func (s *Store) BasePath(rel string) string {
	return filepath.Join(s.BaseDir(), filepath.FromSlash(rel))
}

// storeRoot is overridable for tests via OMAKASE_STORE_DIR.
func storeRoot() (string, error) {
	if d := os.Getenv("OMAKASE_STORE_DIR"); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".omakase", "repos"), nil
}

// repoIdentity picks a stable identity for the repo: the origin URL when
// there is one, otherwise the shared .git directory path. Provisional —
// see the "repo identity" open item on #226.
func repoIdentity(r *Repo) string {
	if url, err := r.git("remote", "get-url", "origin"); err == nil && url != "" {
		return strings.TrimSuffix(strings.TrimSpace(url), ".git")
	}
	return r.CommonDir
}

// pointerFile is where a repo remembers which store slot is its own:
// inside .git, so it survives the repo directory being renamed or
// moved (which would change the computed slot name).
func pointerFile(r *Repo) string { return filepath.Join(r.CommonDir, "omakase-store") }

// OpenStore finds or creates the store for a repo. The pointer file in
// .git wins; the computed name is for first contact.
func OpenStore(r *Repo) (*Store, error) {
	root, err := storeRoot()
	if err != nil {
		return nil, err
	}
	var dir string
	if b, err := os.ReadFile(pointerFile(r)); err == nil {
		name := filepath.Base(strings.TrimSpace(string(b)))
		if name != "" && name != "." {
			dir = filepath.Join(root, name)
		}
	}
	if dir == "" {
		id := repoIdentity(r)
		sum := sha256.Sum256([]byte(id))
		slug := filepath.Base(strings.TrimSuffix(r.Root, "/"))
		// Worktree roots are named after the worktree dir; prefer the
		// main repo's name via the common dir's parent for a stable slug.
		if mainRoot := filepath.Dir(r.CommonDir); filepath.Base(r.CommonDir) == ".git" {
			slug = filepath.Base(mainRoot)
		}
		dir = filepath.Join(root, fmt.Sprintf("%s-%s", slug, hex.EncodeToString(sum[:4])))
	}
	st := &Store{Dir: dir}
	data, err := os.ReadFile(filepath.Join(dir, "omakase.json"))
	if err == nil {
		st.State = &State{}
		if err := json.Unmarshal(data, st.State); err != nil {
			return nil, fmt.Errorf("store record at %s is unreadable: %v", dir, err)
		}
	} else {
		st.State = &State{
			Version: 1,
			RepoID:  repoIdentity(r),
			Files:   map[string]*FileEntry{},
		}
	}
	return st, nil
}

// WritePointer records the store slot in the repo's .git dir.
func (s *Store) WritePointer(r *Repo) error {
	return os.WriteFile(pointerFile(r), []byte(filepath.Base(s.Dir)+"\n"), 0o644)
}

// Save persists the state record atomically (temp + rename), so a
// crash mid-write can never leave a torn record.
func (s *Store) Save() error {
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s.State, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.Dir, "omakase.json.tmp*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(s.Dir, "omakase.json"))
}

// Lock takes an exclusive lock on the store for the whole of one
// engine operation, so a hook sync and a user command can't interleave
// their read-modify-write of the record. Returns a release func.
// On platforms without flock the lock is a no-op (known gap).
func (s *Store) Lock() (func(), error) {
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return nil, err
	}
	return lockFile(filepath.Join(s.Dir, "lock"))
}

// WriteOurs stores your version of a file (whole file, never a patch).
func (s *Store) WriteOurs(rel string, content []byte) error {
	p := s.OursPath(rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, content, 0o644)
}

// WriteBase stores the team's version at capture time (the merge base).
func (s *Store) WriteBase(rel string, content []byte) error {
	p := s.BasePath(rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, content, 0o644)
}

// Forget drops one path from the layer. The stored copy is never
// destroyed: it moves to trash/ in the store, because several git
// operations can make a forget happen without the user asking for one
// (git clean -x, a checkout clobbering an ignored file). Trash is the
// last-resort recovery, overwritten by a later forget of the same path.
func (s *Store) Forget(rel string) {
	delete(s.State.Files, rel)
	trash := filepath.Join(s.Dir, "trash", filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(trash), 0o755); err == nil {
		os.Remove(trash)
		os.Rename(s.OursPath(rel), trash)
	}
	os.Remove(s.OursPath(rel))
	os.Remove(s.BasePath(rel))
	kept := s.State.Notices[:0]
	for _, n := range s.State.Notices {
		if n.Path != rel {
			kept = append(kept, n)
		}
	}
	s.State.Notices = kept
}

// SetNotice replaces any notice for the path; an empty code clears it.
func (s *Store) SetNotice(rel string, code NoticeCode) {
	kept := s.State.Notices[:0]
	for _, n := range s.State.Notices {
		if n.Path != rel {
			kept = append(kept, n)
		}
	}
	s.State.Notices = kept
	if code != "" {
		s.State.Notices = append(s.State.Notices, Notice{Path: rel, Code: code})
	}
}
