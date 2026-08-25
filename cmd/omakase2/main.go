// omakase2 is the v2 switch-model prototype CLI. Three verbs: on, off,
// status. (sync is internal — the git hooks call it.)
package main

import (
	"fmt"
	"os"

	"github.com/Yuncun/omakase-harness/internal/steer"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cwd, err := os.Getwd()
	if err != nil {
		fail(err)
	}
	eng, err := steer.NewEngine(cwd)
	if err != nil {
		fmt.Fprintln(os.Stderr, "omakase needs to be inside a git repository.")
		os.Exit(1)
	}
	switch os.Args[1] {
	case "on":
		if err := eng.On(); err != nil {
			fail(err)
		}
		st := eng.Status()
		if st.Count() == 0 {
			fmt.Println("omakase is on. Change steering files freely — none of it will reach a push.")
		} else {
			fmt.Printf("omakase is on. %s in effect.\n", plural(st.Count(), "file of yours", "files of yours"))
		}
	case "off":
		forget := len(os.Args) > 2 && os.Args[2] == "--forget"
		if forget {
			if err := eng.Forget(); err != nil {
				fail(err)
			}
			fmt.Println("omakase is off and removed from this repo. Your files were discarded with it.")
			return
		}
		if err := eng.Off(); err != nil {
			fail(err)
		}
		fmt.Println("omakase is off. This is the repo exactly as the team shipped it. Your files are kept safe.")
	case "status":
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
		usage()
		os.Exit(2)
	}
}

func render(st *steer.Status) {
	if !st.On {
		fmt.Println("off — this repo is exactly what the team shipped.")
		if st.Count() > 0 {
			fmt.Printf("     %s waiting in your layer; `omakase on` brings them back.\n", plural(st.Count(), "file", "files"))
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
		fmt.Printf("  note: %s\n", n.Text)
	}
	if st.Count() > 0 {
		fmt.Printf("your files live in %s\n", st.StoreDir)
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

func usage() {
	fmt.Fprintln(os.Stderr, `omakase — your own steering files, in any repo, never pushed.

  omakase on       your harness is active; steering changes stay yours
  omakase off      the repo exactly as the team shipped it
  omakase status   what is yours right now`)
}

func fail(err error) {
	fmt.Fprintf(os.Stderr, "omakase hit a problem: %v\n", err)
	os.Exit(1)
}
