package steer

import (
	"sort"
	"strings"
)

// Status is facts, not wording: the command layer renders it.
type Status struct {
	On       bool
	Added    []string
	Edited   []string
	Deleted  []string
	Notices  []Notice
	StoreDir string
	// PullBlocked: team files you hold whose upstream version moved —
	// git will refuse to pull them while you are on.
	PullBlocked []string
}

func (e *Engine) Status() *Status {
	st := &Status{On: e.IsOn(), StoreDir: e.Store.Dir}
	for rel, entry := range e.Store.State.Files {
		switch entry.Kind {
		case KindAdded:
			st.Added = append(st.Added, rel)
		case KindEdited:
			st.Edited = append(st.Edited, rel)
		case KindDeleted:
			st.Deleted = append(st.Deleted, rel)
		}
	}
	sort.Strings(st.Added)
	sort.Strings(st.Edited)
	sort.Strings(st.Deleted)
	st.Notices = append(st.Notices, e.Store.State.Notices...)
	if st.On {
		st.PullBlocked = e.pullBlocked(append(append([]string{}, st.Edited...), st.Deleted...))
	}
	return st
}

// pullBlocked returns the layer paths the upstream branch has newer
// versions of. One git call; empty when there is no upstream.
func (e *Engine) pullBlocked(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	if _, err := e.Repo.git("rev-parse", "--verify", "@{upstream}"); err != nil {
		return nil
	}
	args := append([]string{"diff", "--name-only", "HEAD", "@{upstream}", "--"}, paths...)
	out, err := e.Repo.git(args...)
	if err != nil || out == "" {
		return nil
	}
	var blocked []string
	for _, line := range strings.Split(out, "\n") {
		if line != "" {
			blocked = append(blocked, line)
		}
	}
	return blocked
}

// Count is the layer size, for the statusline's "(n yours)".
func (s *Status) Count() int { return len(s.Added) + len(s.Edited) + len(s.Deleted) }
