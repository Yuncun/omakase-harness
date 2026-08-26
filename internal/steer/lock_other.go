//go:build !unix

package steer

// No flock on this platform yet: operations run unlocked. Known gap,
// tracked for the real build.
func lockFile(path string) (func(), error) { return func() {}, nil }
