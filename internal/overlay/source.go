// This file implements the --source arm of `omakase init`: shorthand/ref
// rewrites, the disposable source cache (refresh-or-reclone, the optional
// #ref pin, fail-closed manifest validation), and the base+delta merge
// staging. RunInit calls expandSource + runSource; the source-conditional
// tails (placed.tsv column 3, $OMK/source, the summary recommends: line)
// are wired through init.go.
//
// The merge base payload's location is handed over by the shims in
// OMAKASE_BASE_PAYLOAD, resolves binary-relative when running from a repo checkout
// checkout, and otherwise comes from the copy embedded in the binary itself
// (see ensureBasePayload — issue #168). OMAKASE_PAYLOAD is never honored
// here: that is the plain-install override, not the merge base.
package overlay

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	basepayload "github.com/Yuncun/omakase-harness"
)

// reOwnerRepo is the owner/repo shorthand test: two path segments, each
// starting alnum then [A-Za-z0-9._-].
var reOwnerRepo = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9][A-Za-z0-9._-]*$`)

// reOwnerRepoSub extends the shorthand with a subpath: owner/repo (same
// charset) plus at least one more segment naming a directory inside the repo
// (`owner/repo/sub/dir`, GitHub Actions' `uses:` shape).
var reOwnerRepoSub = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*)/([A-Za-z0-9][A-Za-z0-9._-]*)/(.+)$`)

// reSourceRef bounds a `#ref` pin to branch and tag shapes, so a pin can never
// reach git as an option or a path.
var reSourceRef = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/+-]*$`)

// reRemoteHelperSource matches a `transport::` prefix. Remote helpers such as
// `ext::` run a command during clone, so such a source is refused.
var reRemoteHelperSource = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9+.-]*::`)

// basePayloadOverride is a test seam for the binary-relative base payload.
// It is "" in production; tests set it because os.Executable points at the
// test binary, not a deployed omakase.
var basePayloadOverride string

// expandSource applies the shorthand / ref / subpath / local-dir-absolutize
// rewrites, returning the clone root, the pinned ref ("" if none), and the
// subpath naming a harness directory inside the source repo ("" for a
// root-level source, i.e. every pre-subpath form). Applied to both a freshly
// given source and a remembered one, so a bare re-run round-trips a pinned
// ref and a subpath; the #ref split can leave source empty (a pathological
// "#ref"), which the caller's branch honors.
//
// Subpath forms (canonical remembered shape: `root//subpath#ref`):
//   - an explicit "//" marker after any scheme — "https://h/x/y//sub#ref",
//     "git@h:x/y//sub", "/local/hub//sub". The marker's presence opts out of
//     the whole-string path-existence guard: the OS collapses "//" in a
//     stat, so an existing /hub/sub would otherwise swallow the marker.
//   - the extended shorthand "owner/repo/sub/dir[#ref]" (GitHub Actions'
//     `uses:` shape) — everything past the second segment is the subpath.
func expandSource(source string) (string, string, string) {
	ref, subpath := "", ""
	if source == "" {
		return source, ref, subpath
	}
	scan := 0
	if i := strings.Index(source, "://"); i >= 0 {
		scan = i + 3 // never read a scheme's own "//" as the marker
	}
	if j := strings.Index(source[scan:], "//"); j >= 0 {
		rest := source[scan+j+2:]
		source = source[:scan+j]
		if k := strings.IndexByte(rest, '#'); k >= 0 { // the first '#' splits
			ref = rest[k+1:]
			rest = rest[:k]
		}
		subpath = strings.Trim(rest, "/")
		// The root still takes the shorthand rewrite ("owner/repo//sub").
		if !pathExists(source) && !isURLish(source) && reOwnerRepo.MatchString(source) {
			source = "https://github.com/" + source
		}
	} else if !pathExists(source) {
		// Shorthand + #ref only when source is not an existing path.
		if i := strings.IndexByte(source, '#'); i >= 0 { // the first '#' splits
			ref = source[i+1:]
			source = source[:i]
		}
		// owner/repo -> a GitHub URL, unless it already looks like a URL/scp
		// path; owner/repo/sub/dir additionally splits off the subpath.
		if !isURLish(source) {
			if reOwnerRepo.MatchString(source) {
				source = "https://github.com/" + source
			} else if m := reOwnerRepoSub.FindStringSubmatch(source); m != nil {
				source = "https://github.com/" + m[1] + "/" + m[2]
				subpath = strings.Trim(m[3], "/")
			}
		}
	}
	// A local directory source becomes absolute before it is cached,
	// ledgered, or remembered: a relative remembered path breaks bare
	// re-runs from another cwd. filepath.Abs cleans without resolving
	// symlinks.
	if source != "" && isDir(source) {
		if abs, err := filepath.Abs(source); err == nil {
			source = abs
		}
	}
	return source, ref, subpath
}

// isURLish reports whether s already contains a scheme ("://") or is an
// scp-style `git@host:...` path; the owner/repo shorthand is not applied
// then.
func isURLish(s string) bool {
	return strings.Contains(s, "://") || strings.HasPrefix(s, "git@")
}

// pathExists reports whether p exists, following symlinks; a dangling
// symlink counts as absent, so the shorthand still applies.
func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// sourceResult carries what a --source install contributes back to RunInit.
type sourceResult struct {
	payload    string // the merged base+delta staging dir (becomes the payload)
	merged     string // the staging dir to clean up on every exit path (== payload)
	label      string // placed.tsv column 3
	remembered string // written to $OMK/source
	recommends string // manifest recommends:, surfaced in the summary
}

// runSource fetches the source into the disposable cache, validates it, and
// stages the base+source merge. On any failure it has already written the
// message and cleaned up any staging dir it created; the caller returns the
// code. On success the caller must `defer os.RemoveAll(result.merged)` so
// the staging dir is removed on every subsequent exit path.
func runSource(source, sourceRef, sourceSub, basePayload string, stdout, stderr io.Writer) (sourceResult, int) {
	if sourceRef != "" && (!reSourceRef.MatchString(sourceRef) || strings.Contains(sourceRef, "..")) {
		fmt.Fprint(stderr, msgSourceRefInvalid)
		return sourceResult{}, 1
	}
	if reRemoteHelperSource.MatchString(source) && !pathExists(source) {
		fmt.Fprint(stderr, msgSourceRemoteHelperRefused)
		return sourceResult{}, 1
	}

	// Fail before any clone/fetch when the merge base is absent: a missing
	// base means an explicit handoff (OMAKASE_BASE_PAYLOAD, see ensureBasePayload)
	// never happened. The message names the path so a bad handoff is
	// diagnosable.
	if info, err := os.Stat(basePayload); err != nil || !info.IsDir() {
		fmt.Fprintf(stderr, msgBasePayloadMissing, basePayload)
		return sourceResult{}, 1
	}

	payloadDir, recommends, code := fetchSource(source, sourceSub, sourceRef, stdout, stderr)
	if code != 0 {
		return sourceResult{}, code // nothing staged yet
	}

	// The label is the canonical source string (root//subpath#ref) — it is
	// what placed.tsv column 3 shows and what $OMK/source remembers, and
	// expandSource round-trips it on a bare re-run.
	label := source
	if sourceSub != "" {
		label += "//" + sourceSub
	}
	if sourceRef != "" {
		label += "#" + sourceRef
	}

	// The staging dir lands under ${TMPDIR:-/tmp}; its random suffix never
	// surfaces — placement derives its rel paths against this dir.
	merged, err := os.MkdirTemp(os.TempDir(), "omakase-merge.")
	if err != nil {
		fmt.Fprintln(stderr, msgMergeTmpFailed)
		return sourceResult{}, 1
	}

	// Copy the base payload tree first. Its existence was checked up top;
	// the message still covers a genuine copy error (permissions, a base
	// that disappeared mid-run).
	if err := copyTree(basePayload, merged); err != nil {
		os.RemoveAll(merged)
		fmt.Fprintf(stderr, msgMergeCopyBaseFailed, basePayload)
		return sourceResult{}, 1
	}

	// Overlay the source delta with replace semantics, one file at a time: a
	// base symlink at the same path is removed and the source wins (never
	// written through), and a source symlink is carried across as a symlink.
	// The per-entry effect is order-independent (each rel is disjoint).
	rels, err := walkPayload(payloadDir)
	if err != nil {
		os.RemoveAll(merged)
		return sourceResult{}, 1
	}
	overlayOne := func(rel string) error {
		dst := filepath.Join(merged, rel)
		// safeMkdirAll: the base (or an earlier delta entry) must never
		// leave a directory symlink that a later file is written through,
		// out of the staging dir.
		if err := safeMkdirAll(merged, filepath.Dir(dst)); err != nil {
			return err
		}
		if err := os.RemoveAll(dst); err != nil { // also clears a base dir at this path
			return err
		}
		return CopyEntry(filepath.Join(payloadDir, rel), dst)
	}
	for _, rel := range rels {
		// A source symlink where the base put a real directory would delete
		// the base files under it wholesale (and the walk never descends the
		// link) — the silent machinery-drop of issue #30b. Refuse; a source
		// replacing a base *file* is the normal delta-wins case.
		if isSymlink(filepath.Join(payloadDir, rel)) &&
			isDir(filepath.Join(merged, rel)) && !isSymlink(filepath.Join(merged, rel)) {
			os.RemoveAll(merged)
			fmt.Fprintf(stderr, msgMergeSymlinkShadowRefused, rel)
			return sourceResult{}, 1
		}
		if err := overlayOne(rel); err != nil {
			os.RemoveAll(merged)
			fmt.Fprintf(stderr, msgMergeOverlayFailed, rel)
			return sourceResult{}, 1
		}
	}

	return sourceResult{
		payload:    merged,
		merged:     merged,
		label:      label,
		remembered: label,
		recommends: recommends,
	}, 0
}

// fetchSource resolves the disposable cache dir from the source slug,
// refreshes an existing clone (or discards and reclones a stale/corrupt
// one), pins an optional #ref, then validates the manifest fail-closed
// before anything is placed. omakase reads one manifest —
// payload/omakase.manifest — so validation runs on srcRoot/payload/omakase.manifest;
// a leftover source-root omakase.manifest is refused (the pre-consolidation
// two-file layout). With a subpath, the source root — where payload/ must live —
// is that directory inside the clone, and the validation runs there, never at
// the repo root. On success it prints the "cached at" line and returns the
// source root's payload/ dir and the manifest's recommends value; on failure it
// writes the message and returns a non-zero code.
func fetchSource(src, subpath, sourceRef string, stdout, stderr io.Writer) (payloadDir, recommends string, code int) {
	// canonical names THIS harness (root + subfolder) in messages and keys
	// the cache, so distinct subfolders of one hub repo get distinct clones —
	// two consumers never contend over one checkout's #ref state.
	canonical := src
	if subpath != "" {
		canonical += "//" + subpath
	}
	cache := sourceCacheDir(canonical)
	srcRoot := cache
	if subpath != "" {
		srcRoot = filepath.Join(cache, filepath.FromSlash(subpath))
	}

	// An existing clone is refreshed to the remote default branch (never
	// merged — cache state has no standing). The refresh runs before the
	// #ref checkout below, so a branch pin does not survive a bare re-run:
	// the hard reset lands the checked-out branch on default-branch content,
	// and re-checking out that branch name yields the default content. A tag
	// pin does survive, since a tag's ref is immutable (see
	// TestBranchPinNotPreserved vs. TestRememberedSourceRoundTrip).
	if isDir(filepath.Join(cache, ".git")) {
		if !refreshCache(cache) {
			// A refresh failure can mean the cache is genuinely corrupt
			// (discard and reclone) or the fetch merely could not reach the
			// remote (offline/transient), in which case the on-disk checkout
			// is still usable — a bare-init repair must survive with no
			// network. Discard only when the cache does not look like a
			// healthy, reusable checkout: HEAD resolves locally and it still
			// carries a manifest + payload/.
			if cacheGitHealthy(cache) &&
				fileRegular(filepath.Join(srcRoot, "payload", "omakase.manifest")) {
				fmt.Fprintf(stderr, msgCacheRefreshFailed, cache)
			} else {
				fmt.Fprintf(stderr, msgCacheCorruptRecloning, cache)
				os.RemoveAll(cache)
			}
		}
	}
	if !isDir(filepath.Join(cache, ".git")) {
		os.RemoveAll(cache)
		os.MkdirAll(filepath.Dir(cache), 0o755)
		// Both -c flags stick in the cache repo's own config, and BOTH are
		// needed for verbatim payload bytes on Windows: autocrlf=false
		// stops Git for Windows' system-config conversion for files with
		// no text attribute, and eol=lf covers files a harness repo marks
		// `* text=auto` (autocrlf=false does NOT — they fall through to
		// core.eol, whose Windows default is CRLF). A converted checkout
		// places CRLF-rewritten bytes and an sh gate script dies at commit
		// time on a \r shebang.
		clone := exec.Command("git", "clone", "-q",
			"-c", "core.autocrlf=false", "-c", "core.eol=lf",
			"-c", "protocol.ext.allow=never", "--", src, cache)
		clone.Stdout = stdout // -q: silent on success
		clone.Stderr = stderr
		if err := clone.Run(); err != nil {
			fmt.Fprintf(stderr, msgCloneFailed, src, cache)
			return "", "", 1
		}
	}

	// Pin to a requested #ref (branch or tag). Tags are fetched first so a
	// tag ref resolves; a tag-fetch failure is ignored.
	if sourceRef != "" {
		gitCacheQuiet(cache, "fetch", "-q", "--tags", "origin") // failure ignored
		co := exec.Command("git", "-C", cache, "-c", "advice.detachedHead=false", "checkout", "-q", sourceRef)
		if err := co.Run(); err != nil {
			fmt.Fprintf(stderr, msgNoSuchRef, src, sourceRef)
			return "", "", 1
		}
	}

	// A subpath must name a real directory inside the clone, fail closed
	// before any of the manifest checks name it as "the source".
	if subpath != "" && !isDir(srcRoot) {
		fmt.Fprintf(stderr, msgNoSuchSubdir, src, subpath)
		return "", "", 1
	}

	// omakase reads one manifest: payload/omakase.manifest (the copy init places
	// and snapshots). A leftover source-root omakase.manifest is the
	// pre-consolidation two-file layout; refuse fail-closed rather than silently
	// ignore its name:/version:/recommends: (or gate: blocks) where omakase never
	// reads them.
	if fileRegular(filepath.Join(srcRoot, "omakase.manifest")) {
		fmt.Fprintf(stderr, msgRootManifestRefused, canonical)
		return "", "", 1
	}

	// Fail-closed manifest validation, before anything is placed.
	payloadDir = filepath.Join(srcRoot, "payload")
	if !isDir(payloadDir) || !dirNonEmpty(payloadDir) {
		fmt.Fprintf(stderr, msgNoPayloadTree, canonical)
		return "", "", 1
	}
	manifestPath := filepath.Join(payloadDir, "omakase.manifest")
	if !fileRegular(manifestPath) {
		fmt.Fprintf(stderr, msgNoManifest, canonical)
		return "", "", 1
	}
	manifest, _ := os.ReadFile(manifestPath)
	name := manifestField(manifest, "name")
	if name == "" {
		fmt.Fprintf(stderr, msgManifestNoName, canonical)
		return "", "", 1
	}
	ver := manifestField(manifest, "version")
	recommends = manifestField(manifest, "recommends")

	verPart := ""
	if ver != "" {
		verPart = ", version: " + ver
	}
	// The resolved commit is the provenance a bare re-run otherwise hides: a
	// remembered source is silently refreshed to remote HEAD before its
	// payload (gates included) is re-placed, so the line names exactly what
	// was just adopted (issue #38).
	commitPart := ""
	if c := gitCacheOut(cache, "rev-parse", "--short", "HEAD"); c != "" {
		commitPart = ", commit " + c
	}
	fmt.Fprintf(stdout, msgSourceCached, canonical, name, verPart, commitPart, cache)
	return payloadDir, recommends, 0
}

// refreshCache fetches origin, sets the remote HEAD (failure ignored),
// reads the default branch, and hard-resets to it. Returns true iff the
// whole chain succeeds; false tells the caller to discard and reclone. All
// child output is discarded.
func refreshCache(cache string) bool {
	if !gitCacheQuiet(cache, "fetch", "-q", "origin") {
		return false
	}
	gitCacheQuiet(cache, "remote", "set-head", "origin", "-a") // failure ignored
	def := gitCacheOut(cache, "symbolic-ref", "--short", "refs/remotes/origin/HEAD")
	if def == "" {
		return false
	}
	return gitCacheQuiet(cache, "reset", "-q", "--hard", def)
}

// sourceCacheDir is "${XDG_CACHE_HOME:-$HOME/.cache}/omakase/sources/<slug>",
// built by string concatenation; the path is printed verbatim in the
// "cached at" and "stale or corrupt" messages.
func sourceCacheDir(src string) string {
	root := os.Getenv("XDG_CACHE_HOME")
	if root == "" {
		// os.UserHomeDir, not $HOME: native Windows leaves HOME unset.
		home, _ := os.UserHomeDir()
		root = home + "/.cache"
	}
	return root + "/omakase/sources/" + sourceSlug(src)
}

// sourceSlug is a filesystem-safe basename (first 50 bytes) plus "-" plus
// the first 8 hex of sha256(src), so distinct sources never collide and one
// source always maps to one dir.
func sourceSlug(src string) string {
	sum := sha256.Sum256([]byte(src))
	urlhash := hex.EncodeToString(sum[:])
	base := sanitizeBase(src)
	if len(base) > 50 { // first 50 bytes; base is ASCII after sanitizeBase
		base = base[:50]
	}
	return base + "-" + urlhash[:8]
}

// sanitizeBase reduces src to its basename with trailing separator runs
// and a ".git" suffix stripped, every byte outside [A-Za-z0-9._-] replaced
// with '-', and "" mapped to "source". Both separators count on Windows,
// where a local source path arrives backslashed — otherwise the whole path
// becomes the "basename" and the slug is unreadable.
func sanitizeBase(src string) string {
	cut := "/"
	if runtime.GOOS == "windows" {
		cut = `/\`
	}
	s := strings.TrimRight(src, cut)
	if i := strings.LastIndexAny(s, cut); i >= 0 {
		s = s[i+1:] // basename
	}
	s = strings.TrimSuffix(s, ".git")
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('-')
		}
	}
	out := b.String()
	if out == "" {
		return "source"
	}
	return out
}

// manifestField returns the value of the first line beginning "<key>:",
// with whitespace after the colon and all trailing whitespace (including
// CR) stripped, so a CRLF manifest never leaks a ^M downstream; "" when no
// such line exists. Control bytes (C0 + DEL) are deleted: the manifest is
// attacker-supplied and these values are echoed to the terminal, where an
// embedded ESC/BEL could spoof the install output (issue #32).
func manifestField(content []byte, key string) string {
	prefix := key + ":"
	const ws = " \t\r\n\v\f" // POSIX [[:space:]]
	sc := bufio.NewScanner(bytes.NewReader(content))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		v := line[len(prefix):]
		v = strings.TrimLeft(v, ws)
		v = strings.TrimRight(v, ws)
		return strings.Map(func(r rune) rune {
			if r < 0x20 || r == 0x7f {
				return -1
			}
			return r
		}, v)
	}
	return ""
}

// dirNonEmpty reports whether the directory has at least one entry,
// including dotfiles.
func dirNonEmpty(dir string) bool {
	entries, err := os.ReadDir(dir)
	return err == nil && len(entries) > 0
}

// copyTree copies the contents of src into dst, recursing real directories
// and preserving symlinks (never following them). Fresh directories are
// created 0o755 masked by umask; regular files and symlinks go through
// CopyEntry. dst must already exist.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(src, path)
		if rerr != nil {
			return rerr
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		t := d.Type()
		if t.IsRegular() || t&os.ModeSymlink != 0 {
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			return CopyEntry(path, target)
		}
		return nil // skip other special files (fifos/sockets) — a payload never ships them
	})
}

// cacheGitHealthy reports whether cache/.git is a structurally sound git
// checkout — HEAD resolves to a real object — using a purely local git
// operation. A mangled ref store fails this; a healthy checkout whose remote
// has gone unreachable passes it.
func cacheGitHealthy(cache string) bool {
	return gitCacheQuiet(cache, "rev-parse", "--verify", "-q", "HEAD")
}

// gitCacheQuiet runs `git -C cache <args...>` with all child output
// discarded, returning whether it exited 0.
func gitCacheQuiet(cache string, args ...string) bool {
	return exec.Command("git", append([]string{"-C", cache}, args...)...).Run() == nil
}

// gitCacheOut runs `git -C cache <args...>` and returns its stdout with
// trailing newlines stripped, "" on any error, with stderr suppressed.
func gitCacheOut(cache string, args ...string) string {
	out, err := exec.Command("git", append([]string{"-C", cache}, args...)...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimRight(string(out), "\n")
}

// ensureBasePayload resolves the base harness payload to an on-disk
// directory. This is not the OMAKASE_PAYLOAD override, which applies only
// to a plain install, never the merge base. Per-tier failure behavior:
//
//   - basePayloadOverride (test seam) and OMAKASE_BASE_PAYLOAD (the shim
//     handoff) are EXPLICIT: they are returned verbatim, even when the path
//     is missing — a bad handoff must fail loudly downstream (runSource's
//     stat guard), never be papered over with the embedded copy.
//   - The binary-relative ../payload sibling is DERIVED, not configured: if
//     it exists it wins (the dev loop — edit payload/, re-init —
//     keeps working); if not, this is a binary installed alone (brew,
//     release tarball, go install — issue #168) and the embedded copy is
//     extracted to the machine cache and used.
func ensureBasePayload() (string, error) {
	if basePayloadOverride != "" {
		return basePayloadOverride, nil
	}
	if v := os.Getenv("OMAKASE_BASE_PAYLOAD"); v != "" {
		return v, nil
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Join(filepath.Dir(filepath.Dir(exe)), "payload")
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			return dir, nil
		}
	}
	return extractEmbeddedBase()
}

// extractEmbeddedBase materializes basepayload.FS under
// ${XDG_CACHE_HOME:-$HOME/.cache}/omakase/basepayload/<content-hash>/,
// stripping the leading "payload/" so the returned dir is the payload root
// itself. Scripts get the exec bit (placement re-adds it anyway; this keeps
// the cache copy runnable for inspection). Extraction goes to a tmp dir
// then renames, so a crash never leaves a half tree at the final path; a
// concurrent extraction losing the rename race reuses the winner's dir.
func extractEmbeddedBase() (string, error) {
	cache := os.Getenv("XDG_CACHE_HOME")
	if cache == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("no XDG_CACHE_HOME and no home dir: %w", err)
		}
		cache = filepath.Join(home, ".cache")
	}

	sum := sha256.New()
	var rels []string
	err := fs.WalkDir(basepayload.FS, "payload", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, err := fs.ReadFile(basepayload.FS, path)
		if err != nil {
			return err
		}
		fmt.Fprintf(sum, "%s\x00%d\x00", path, len(data))
		sum.Write(data)
		rels = append(rels, strings.TrimPrefix(path, "payload/"))
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("read embedded base payload: %w", err)
	}
	if len(rels) == 0 {
		return "", fmt.Errorf("embedded base payload is empty")
	}

	dest := filepath.Join(cache, "omakase", "basepayload", hex.EncodeToString(sum.Sum(nil))[:12])
	if info, err := os.Stat(dest); err == nil && info.IsDir() {
		return dest, nil // already extracted (same content hash = same bytes)
	}

	tmp := dest + ".tmp." + strconv.Itoa(os.Getpid())
	for _, rel := range rels {
		data, err := fs.ReadFile(basepayload.FS, "payload/"+rel)
		if err != nil {
			return "", err
		}
		mode := os.FileMode(0o644)
		if strings.HasSuffix(rel, ".sh") {
			mode = 0o755
		}
		full := filepath.Join(tmp, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			os.RemoveAll(tmp)
			return "", err
		}
		if err := os.WriteFile(full, data, mode); err != nil {
			os.RemoveAll(tmp)
			return "", err
		}
	}
	if err := os.Rename(tmp, dest); err != nil {
		os.RemoveAll(tmp)
		if info, statErr := os.Stat(dest); statErr == nil && info.IsDir() {
			return dest, nil // lost the race to a concurrent extraction
		}
		return "", err
	}
	return dest, nil
}
