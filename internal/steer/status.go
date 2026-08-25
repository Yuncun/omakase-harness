package steer

import "sort"

// Status is facts, not wording: the command layer renders it.
type Status struct {
	On       bool
	Added    []string
	Edited   []string
	Deleted  []string
	Notices  []Notice
	StoreDir string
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
	return st
}

// Count is the layer size, for the statusline's "(n yours)".
func (s *Status) Count() int { return len(s.Added) + len(s.Edited) + len(s.Deleted) }
