package steer

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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
}

// Notice is a plain-word message surfaced by status; never an error dump.
type Notice struct {
	Path string `json:"path"`
	Text string `json:"text"`
}

// State is the persisted store record (omakase.json).
type State struct {
	Version   int                   `json:"version"`
	RepoID    string                `json:"repoId"`    // identity string the store dir was derived from
	Checkouts map[string]bool       `json:"checkouts"` // working-copy root -> ON?
	Files     map[string]*FileEntry `json:"files"`     // repo-relative path -> entry
	Notices   []Notice              `json:"notices,omitempty"`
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

// OpenStore finds or creates the store for a repo.
func OpenStore(r *Repo) (*Store, error) {
	root, err := storeRoot()
	if err != nil {
		return nil, err
	}
	id := repoIdentity(r)
	sum := sha256.Sum256([]byte(id))
	slug := filepath.Base(strings.TrimSuffix(r.Root, "/"))
	// Worktree roots are named after the worktree dir; prefer the main
	// repo's name via the common dir's parent for a stable slug.
	if mainRoot := filepath.Dir(r.CommonDir); filepath.Base(r.CommonDir) == ".git" {
		slug = filepath.Base(mainRoot)
	}
	dir := filepath.Join(root, fmt.Sprintf("%s-%s", slug, hex.EncodeToString(sum[:4])))
	st := &Store{Dir: dir}
	data, err := os.ReadFile(filepath.Join(dir, "omakase.json"))
	if err == nil {
		st.State = &State{}
		if err := json.Unmarshal(data, st.State); err != nil {
			return nil, fmt.Errorf("store record at %s is unreadable: %v", dir, err)
		}
	} else {
		st.State = &State{
			Version:   1,
			RepoID:    id,
			Checkouts: map[string]bool{},
			Files:     map[string]*FileEntry{},
		}
	}
	return st, nil
}

// Save persists the state record.
func (s *Store) Save() error {
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s.State, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(s.Dir, "omakase.json"), append(data, '\n'), 0o644)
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

// Forget drops one path from the layer entirely.
func (s *Store) Forget(rel string) {
	if os.Getenv("OMAKASE_DEBUG") != "" {
		buf := make([]byte, 4096)
		n := runtime.Stack(buf, false)
		fmt.Fprintf(os.Stderr, "DEBUG Forget %s\n%s\n", rel, buf[:n])
	}
	delete(s.State.Files, rel)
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

// SetNotice replaces any notice for the path with the given text; empty
// text clears it.
func (s *Store) SetNotice(rel, text string) {
	kept := s.State.Notices[:0]
	for _, n := range s.State.Notices {
		if n.Path != rel {
			kept = append(kept, n)
		}
	}
	s.State.Notices = kept
	if text != "" {
		s.State.Notices = append(s.State.Notices, Notice{Path: rel, Text: text})
	}
}
