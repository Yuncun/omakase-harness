// omakase2 is the v2 switch-model prototype CLI. Three verbs: on, off,
// status. (sync is internal — the git hooks call it.)
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Yuncun/omakase-harness/internal/steer"
)

func main() {
	if len(os.Args) < 2 {
		usage(os.Stderr)
		os.Exit(2)
	}
	verb := os.Args[1]
	if verb == "help" || verb == "--help" || verb == "-h" {
		usage(os.Stdout)
		return
	}
	cwd, err := os.Getwd()
	if err != nil {
		fail("starting up", err)
	}
	eng, err := steer.NewEngine(cwd)
	if err != nil {
		if errors.Is(err, steer.ErrNotARepo) {
			fmt.Fprintln(os.Stderr, "omakase needs to be inside a git repository.")
		} else {
			fmt.Fprintf(os.Stderr, "omakase can't read its record of your files.\n%v\nYour files are still in that folder. Move it aside and run `omakase on` to start over.\n", err)
		}
		os.Exit(1)
	}
	switch verb {
	case "on":
		if len(os.Args) > 2 {
			unknownArgs(verb, os.Args[2:])
		}
		if err := eng.On(); err != nil {
			var op *steer.OpInProgressError
			var hp *steer.HooksPathError
			switch {
			case errors.As(err, &op):
				fmt.Println("This repo is in the middle of a merge or rebase. Finish that first, then run `omakase on`.")
				os.Exit(1)
			case errors.As(err, &hp):
				fmt.Println("This repo keeps its git hooks in a folder the team owns (" + hp.Dir + "),")
				fmt.Println("and omakase won't change team files. This repo isn't supported yet.")
				os.Exit(1)
			}
			fail("turning on", err)
		}
		st := eng.Status()
		if st.Count() == 0 {
			fmt.Println("omakase is on. Change steering files freely — none of it will reach a push.")
		} else {
			fmt.Printf("omakase is on. %s in effect. Change steering files freely — none of it will reach a push.\n", plural(st.Count(), "file of yours", "files of yours"))
		}
	case "off":
		forget := false
		for _, a := range os.Args[2:] {
			if a == "--forget" {
				forget = true
			} else {
				unknownArgs(verb, []string{a})
			}
		}
		if forget {
			if err := eng.Forget(); err != nil {
				var so *steer.StillOnError
				if errors.As(err, &so) {
					fmt.Println("omakase is still on in another copy of this repo:")
					fmt.Println("  " + so.Root)
					fmt.Println("Turn it off there first, then run this again.")
					os.Exit(1)
				}
				fail("removing omakase from this repo", err)
			}
			fmt.Println("omakase is removed from this repo. Your files for it were discarded.")
			return
		}
		if err := eng.Off(); err != nil {
			fail("turning off", err)
		}
		st := eng.Status()
		if st.Count() > 0 {
			fmt.Printf("omakase is off. This is the repo exactly as the team shipped it. %s kept — `omakase on` puts them back.\n", plural(st.Count(), "file of yours", "files of yours"))
		} else {
			fmt.Println("omakase is off. This is the repo exactly as the team shipped it.")
		}
	case "status":
		if len(os.Args) > 2 {
			unknownArgs(verb, os.Args[2:])
		}
		// Bring the record up to date first, so the answer is true even
		// when no git event has run since the user's last change.
		if eng.IsOn() {
			if err := eng.Sync(); err != nil {
				fail("checking this repo", err)
			}
		}
		render(eng.Status())
	case "sync":
		// Hook entry point: silent, and never fails the calling git
		// command. When the calling git command was run by omakase
		// itself, this is a reentrant hook firing — that sync is already
		// in progress, so do nothing.
		if !steer.InternalCall() {
			_ = eng.Sync()
		}
	default:
		usage(os.Stderr)
		os.Exit(2)
	}
}

func render(st *steer.Status) {
	if !st.On {
		fmt.Println("off — this repo is exactly what the team shipped.")
		if st.Count() > 0 {
			fmt.Printf("     %s of yours kept; `omakase on` puts them back.\n", plural(st.Count(), "file", "files"))
		}
		return
	}
	fmt.Printf("on — %s\n", plural(st.Count(), "file is yours", "files are yours"))
	for _, p := range st.Added {
		fmt.Printf("  added    %s\n", p)
	}
	for _, p := range st.Edited {
		fmt.Printf("  edited   %s\n", p)
	}
	for _, p := range st.Deleted {
		fmt.Printf("  deleted  %s\n", p)
	}
	for _, n := range st.Notices {
		fmt.Printf("  note: %s\n", noticeText(n))
	}
	if len(st.PullBlocked) > 0 {
		fmt.Printf("\n  the team has newer versions of: %s\n", strings.Join(st.PullBlocked, ", "))
		fmt.Println("  git will not pull them while your versions are in place. To take them:")
		fmt.Println("      omakase off")
		fmt.Println("      git pull")
		fmt.Println("      omakase on")
	}
	if st.Count() > 0 {
		fmt.Printf("your files live in %s\n", tildePath(st.StoreDir))
	}
}

// noticeText is the wording layer for notice facts recorded by the
// engine.
func noticeText(n steer.Notice) string {
	switch n.Code {
	case steer.NoticeConflict:
		return "the team changed the same lines of " + n.Path + " that you changed. What you see is your version. To read theirs: omakase off, open the file, omakase on. Editing the file settles it."
	case steer.NoticeTeamTookPath:
		return "the team now ships its own " + n.Path + ". Yours is what you see; theirs is one `omakase off` away."
	case steer.NoticeStoreBroken:
		return "omakase lost its stored copy of " + n.Path + ", so that file went back to the team's version."
	}
	return string(n.Code) + ": " + n.Path
}

func tildePath(p string) string {
	if home, err := os.UserHomeDir(); err == nil {
		if rel, err := filepath.Rel(home, p); err == nil && !strings.HasPrefix(rel, "..") {
			return "~/" + filepath.ToSlash(rel)
		}
	}
	return p
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

func unknownArgs(verb string, args []string) {
	fmt.Fprintf(os.Stderr, "omakase %s doesn't take %q. Nothing was changed.\n", verb, strings.Join(args, " "))
	os.Exit(2)
}

func usage(w *os.File) {
	fmt.Fprintln(w, `omakase — your own steering files, in any repo, never pushed.

  omakase on              your files are in effect here
  omakase off             the repo exactly as the team shipped it
  omakase status          what is yours right now
  omakase off --forget    delete your files for this repo, for good`)
}

func fail(doing string, err error) {
	fmt.Fprintf(os.Stderr, "omakase couldn't finish %s.\nDetails: %v\n", doing, err)
	os.Exit(1)
}
