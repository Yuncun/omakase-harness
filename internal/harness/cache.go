package harness

import (
	"os"
	"path/filepath"
)

// CacheHome returns the machine cache root. XDG_CACHE_HOME wins; otherwise
// os.UserHomeDir, not $HOME, keeps native Windows working where HOME is unset.
// It errors when neither location resolves.
func CacheHome() (string, error) {
	if cache := os.Getenv("XDG_CACHE_HOME"); cache != "" {
		return cache, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if home == "" {
		return "", os.ErrNotExist
	}
	return filepath.Join(home, ".cache"), nil
}

// CacheDir returns a path below the omakase machine cache, or "" when the
// cache root cannot be resolved.
func CacheDir(parts ...string) string {
	cache, err := CacheHome()
	if err != nil {
		return ""
	}
	return filepath.Join(append([]string{cache, "omakase"}, parts...)...)
}
