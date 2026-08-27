package gitx

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
)

func TestSplitNUL(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{name: "trailing NUL", in: "a\x00b\x00", want: []string{"a", "b"}},
		{name: "embedded newline", in: "a\nb\x00", want: []string{"a\nb"}},
		{name: "empty", in: "", want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SplitNUL(tt.in); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("SplitNUL(%q) = %#v, want %#v", tt.in, got, tt.want)
			}
		})
	}
}

func TestGitCommands(t *testing.T) {
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "config", "user.email", "t@t")
	runGit(t, dir, "config", "user.name", "t")
	if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("tracked\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "tracked.txt")

	if got, err := Out(dir, "ls-files", "--"); err != nil || got != "tracked.txt" {
		t.Fatalf("Out(ls-files) = %q, %v; want tracked.txt, nil", got, err)
	}
	if got, err := Out(dir, "not-a-git-command"); err == nil || got != "" {
		t.Fatalf("Out(invalid) = %q, %v; want empty and an error", got, err)
	}
	if got := OutOr(dir, "not-a-git-command"); got != "" {
		t.Fatalf("OutOr(invalid) = %q, want empty", got)
	}
	if !Quiet(dir, "rev-parse", "--git-dir") {
		t.Fatal("Quiet(rev-parse) = false, want true")
	}
	if Quiet(dir, "rev-parse", "--verify", "missing") {
		t.Fatal("Quiet(missing ref) = true, want false")
	}
	if !Tracked(dir, "tracked.txt") {
		t.Fatal("Tracked(tracked.txt) = false, want true")
	}
	if Tracked(dir, "missing.txt") {
		t.Fatal("Tracked(missing.txt) = true, want false")
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}
