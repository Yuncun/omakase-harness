package fsx

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestPredicates(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	subdir := filepath.Join(dir, "dir")
	missing := filepath.Join(dir, "missing")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(subdir, 0o755); err != nil {
		t.Fatal(err)
	}

	if !Exists(file) || !Exists(subdir) || Exists(missing) {
		t.Fatal("unexpected Exists result")
	}
	if !IsDir(subdir) || IsDir(file) || IsDir(missing) {
		t.Fatal("unexpected IsDir result")
	}
	if !IsRegular(file) || IsRegular(subdir) || IsRegular(missing) {
		t.Fatal("unexpected IsRegular result")
	}
	if IsSymlink(file) || IsSymlink(subdir) || IsSymlink(missing) {
		t.Fatal("unexpected IsSymlink result")
	}

	if runtime.GOOS == "windows" {
		t.Skip("symlink creation may require elevated Windows privileges")
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink("file", link); err != nil {
		t.Fatal(err)
	}
	if !Exists(link) || !IsRegular(link) || !IsSymlink(link) {
		t.Fatal("unexpected symlink result")
	}
	dangling := filepath.Join(dir, "dangling")
	if err := os.Symlink("missing", dangling); err != nil {
		t.Fatal(err)
	}
	if Exists(dangling) || IsRegular(dangling) || !IsSymlink(dangling) {
		t.Fatal("unexpected dangling symlink result")
	}
}
