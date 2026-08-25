#!/usr/bin/env bash
# Edge cases for the v2 switch prototype: nested and near-miss paths, the
# user's own .git/info/exclude and git hooks, full uninstall, path
# collisions, a repo with no commits, status wording, byte fidelity.
# Run: bash tests/proto-switch-edges.test.sh </dev/null
set -u
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
export OMAKASE_STORE_DIR="$WORK/store"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t

OMA="$WORK/omakase2"
(cd "$ROOT" && go build -o "$OMA" ./cmd/omakase2) || { echo "FAIL build"; exit 1; }

PASS=0; FAILED=0
check() { # check <desc> <cmd...>
  local desc="$1"; shift
  if "$@" >/dev/null 2>&1; then PASS=$((PASS+1)); else FAILED=$((FAILED+1)); echo "FAIL: $desc"; fi
}
checknot() {
  local desc="$1"; shift
  if "$@" >/dev/null 2>&1; then FAILED=$((FAILED+1)); echo "FAIL: $desc"; else PASS=$((PASS+1)); fi
}

# --- assertion helpers (shell functions so check can call them directly) ---
gitclean()  { test -z "$(git status --porcelain)"; }
gitshows()  { git status --porcelain | grep -q -- "$1"; }
gitcount()  { test "$(git status --porcelain | grep -c .)" -eq "$1"; }
nofile()    { ! test -e "$1"; }
sgrep()     { "$OMA" status | grep -q -- "$1"; }
scount()    { test "$("$OMA" status | grep -cE '^  (added|edited|deleted) ')" -eq "$1"; }

# seed <name>: bare origin + a seed clone at $WORK/<name>-seed, cwd left there
seed() {
  git init -q --bare "$WORK/$1.git"
  git clone -q "$WORK/$1.git" "$WORK/$1-seed" 2>/dev/null
  cd "$WORK/$1-seed"
}
# mine <name>: clone the origin to $WORK/<name>-me, cwd left there
mine() {
  git clone -q "$WORK/$1.git" "$WORK/$1-me"
  cd "$WORK/$1-me"
}

echo "--- 1. nested steering files ---"
seed s1
mkdir -p src/backend docs
printf 'nested team rules\n' > src/backend/AGENTS.md
printf 'a backup, not steering\n' > docs/AGENTS.md.bak
echo "package main" > main.go
git add -A && git commit -qm seed && git push -q
mine s1
"$OMA" on >/dev/null
printf 'my nested rules\n' > src/backend/AGENTS.md
printf 'my backup edit\n' > docs/AGENTS.md.bak
"$OMA" sync
checknot "1 nested AGENTS.md hidden from git" gitshows "src/backend/AGENTS.md"
check    "1 .bak stays a normal git change"   gitshows "docs/AGENTS.md.bak"
check    "1 only the .bak is a git change"    gitcount 1
check    "1 layer holds the nested file"      sgrep "edited   src/backend/AGENTS.md"
check    "1 layer holds only that"            scount 1

echo "--- 2. unmanaged near-misses untouched ---"
seed s2
mkdir -p .github/workflows
printf 'team readme\n' > README.md
printf 'name: ci\n' > .github/workflows/ci.yml
printf 'pre-commit: {}\n' > lefthook.yml
printf 'team rules\n' > AGENTS.md
git add -A && git commit -qm seed && git push -q
mine s2
"$OMA" on >/dev/null
printf 'my readme\n' > README.md
printf 'name: mine\n' > .github/workflows/ci.yml
printf 'pre-commit: mine\n' > lefthook.yml
printf 'my rules\n' > AGENTS.md
"$OMA" sync
check "2 README.md is a normal git change"    gitshows "README.md"
check "2 ci.yml is a normal git change"       gitshows ".github/workflows/ci.yml"
check "2 lefthook.yml is a normal git change" gitshows "lefthook.yml"
check "2 exactly 3 git changes"               gitcount 3
check "2 only AGENTS.md is in the layer"      scount 1
check "2 AGENTS.md is the edited one"         sgrep "edited   AGENTS.md"

echo "--- 3. the user's own .git/info/exclude survives ---"
seed s3
printf 'team rules\n' > AGENTS.md
git add -A && git commit -qm seed && git push -q
mine s3
mkdir -p .git/info
printf '# my own ignores\nscratch.txt\n' > .git/info/exclude
"$OMA" on >/dev/null
printf 'my rules\n' > AGENTS.md
"$OMA" sync
check "3 personal exclude line survives on"   grep -q '^scratch.txt$' .git/info/exclude
check "3 omakase block present while on"      grep -q '>>> omakase >>>' .git/info/exclude
"$OMA" off >/dev/null
check "3 personal exclude line survives off"  grep -q '^scratch.txt$' .git/info/exclude
checknot "3 omakase block gone while off"     grep -q '>>> omakase >>>' .git/info/exclude
"$OMA" on >/dev/null
check "3 personal line survives re-on"        grep -q '^scratch.txt$' .git/info/exclude
"$OMA" off --forget >/dev/null
check "3 personal line survives --forget"     grep -q '^scratch.txt$' .git/info/exclude
check "3 personal comment survives --forget"  grep -q '^# my own ignores$' .git/info/exclude
checknot "3 omakase block gone after forget"  grep -q 'omakase' .git/info/exclude

echo "--- 4. a pre-existing git hook is preserved ---"
seed s4
printf 'team rules\n' > AGENTS.md
echo "package main" > main.go
git add -A && git commit -qm seed && git push -q
mine s4
cat > .git/hooks/post-merge <<EOF
#!/bin/sh
echo fired >> "$WORK/s4-hooklog"
EOF
chmod +x .git/hooks/post-merge
cp .git/hooks/post-merge "$WORK/s4-hook-original"
"$OMA" on >/dev/null
mkdir -p .claude/skills/mine
echo "my skill" > .claude/skills/mine/SKILL.md
"$OMA" sync
check "4 custom hook body still there"        grep -q 's4-hooklog' .git/hooks/post-merge
check "4 omakase block added to hook"         grep -q '>>> omakase >>>' .git/hooks/post-merge
# wipe the exclude block by hand: only a real sync run puts it back
printf '# untouched\n' > .git/info/exclude
cd "$WORK/s4-seed" && echo "team code" >> main.go && git add -A && git commit -qm code && git push -q
cd "$WORK/s4-me" && git pull -q
check "4 custom hook fired on pull"           test -s "$WORK/s4-hooklog"
check "4 omakase sync also ran on pull"       grep -q '>>> omakase >>>' .git/info/exclude
check "4 my added file survived the pull"     test -f .claude/skills/mine/SKILL.md
"$OMA" off --forget >/dev/null
check "4 custom hook restored byte-for-byte"  cmp -s .git/hooks/post-merge "$WORK/s4-hook-original"
checknot "4 no omakase block left in hook"    grep -q 'omakase' .git/hooks/post-merge

echo "--- 5. off --forget is a full uninstall ---"
seed s5
printf 'team rules\n' > AGENTS.md
mkdir -p .claude/skills/teamskill
echo "team skill" > .claude/skills/teamskill/SKILL.md
echo "package main" > main.go
git add -A && git commit -qm seed && git push -q
mine s5
"$OMA" on >/dev/null
printf 'my rules\n' > AGENTS.md
mkdir -p .claude/skills/mine
echo "my skill" > .claude/skills/mine/SKILL.md
rm -rf .claude/skills/teamskill
"$OMA" sync
check "5 layer holds 3 before forget"         scount 3
check "5 store slot exists before forget"     bash -c 'ls -d "$OMAKASE_STORE_DIR"/s5-me-*'
"$OMA" off --forget >/dev/null
checknot "5 store slot gone"                  bash -c 'ls -d "$OMAKASE_STORE_DIR"/s5-me-*'
checknot "5 post-merge hook gone"             test -e .git/hooks/post-merge
checknot "5 post-checkout hook gone"          test -e .git/hooks/post-checkout
checknot "5 post-rewrite hook gone"           test -e .git/hooks/post-rewrite
check "5 no skip-worktree bits left"          bash -c 'test -z "$(git ls-files -v | grep -E "^[a-z]")"'
git clone -q "$WORK/s5.git" "$WORK/s5-fresh"
check "5 repo equals a fresh clone"           diff -r --exclude=.git "$WORK/s5-me" "$WORK/s5-fresh"
check "5 git status clean after forget"       gitclean

echo "--- 6. edits made while off become yours at on ---"
seed s6
printf 'team rules\n' > AGENTS.md
git add -A && git commit -qm seed && git push -q
mine s6
printf 'my rules before ever turning on\n' > AGENTS.md
check "6 edit is a git change while off"      gitshows "AGENTS.md"
"$OMA" on >/dev/null
check "6 git status clean after on"           gitclean
check "6 my content still on disk"            grep -q 'before ever turning on' AGENTS.md
check "6 layer holds it as edited"            sgrep "edited   AGENTS.md"
"$OMA" off >/dev/null
check "6 off restores team content"           grep -q '^team rules$' AGENTS.md
printf 'a second edit, made while off\n' > AGENTS.md
"$OMA" on >/dev/null
check "6 second off-time edit is captured"    grep -q 'second edit' AGENTS.md
check "6 still clean to git"                  gitclean

echo "--- 7. team ships a file where you added one ---"
# Two routes reach the same collision; both must end the same way — your
# version in effect, the entry reclassified as an edit of the team's file,
# skip-worktree set so git sees nothing, and a note in status.
# Route A: pull while ON. Route B: off, pull, on.
seed s7
printf 'team rules\n' > AGENTS.md
echo "package main" > main.go
git add -A && git commit -qm seed && git push -q
mine s7
"$OMA" on >/dev/null
mkdir -p .claude/skills/x
printf 'my version of x\n' > .claude/skills/x/SKILL.md
"$OMA" sync
check "7A mine starts as added"               sgrep "added    .claude/skills/x/SKILL.md"
cd "$WORK/s7-seed"
mkdir -p .claude/skills/x
printf 'team version of x\n' > .claude/skills/x/SKILL.md
git add -A && git commit -qm "team adds x" && git push -q
cd "$WORK/s7-me"
git pull -q 2>/dev/null
"$OMA" sync
check "7A my version stays in effect"         grep -q 'my version of x' .claude/skills/x/SKILL.md
check "7A entry became edited"                sgrep "edited   .claude/skills/x/SKILL.md"
check "7A status carries the collision note"  sgrep "note: the team now has its own .claude/skills/x/SKILL.md"
check "7A store still holds my version"       bash -c 'grep -q "my version of x" "$OMAKASE_STORE_DIR"/s7-me-*/ours/.claude/skills/x/SKILL.md'
check "7A skip-worktree now set"              bash -c 'git ls-files -v .claude/skills/x/SKILL.md | grep -q "^S"'
check "7A nothing leaks to git"               gitclean
"$OMA" off >/dev/null
check "7A off shows the team version"         grep -q 'team version of x' .claude/skills/x/SKILL.md
"$OMA" on >/dev/null
check "7A on brings mine back"                grep -q 'my version of x' .claude/skills/x/SKILL.md

# Route B: the collision arrives while omakase is off.
"$OMA" off >/dev/null
mkdir -p .claude/skills/y
printf 'my version of y\n' > .claude/skills/y/SKILL.md
"$OMA" on >/dev/null
check "7B mine starts as added"               sgrep "added    .claude/skills/y/SKILL.md"
"$OMA" off >/dev/null
cd "$WORK/s7-seed"
git pull -q
mkdir -p .claude/skills/y
printf 'team version of y\n' > .claude/skills/y/SKILL.md
git add -A && git commit -qm "team adds y" && git push -q
cd "$WORK/s7-me"
check "7B pull works while off"               git pull -q
"$OMA" on >/dev/null
check "7B my version is in effect"            grep -q 'my version of y' .claude/skills/y/SKILL.md
check "7B entry became edited"                sgrep "edited   .claude/skills/y/SKILL.md"
check "7B status carries the note"            sgrep "note: the team now has its own .claude/skills/y/SKILL.md"
check "7B skip-worktree set"                  bash -c 'git ls-files -v .claude/skills/y/SKILL.md | grep -q "^S"'
check "7B nothing leaks to git"               gitclean

echo "--- 8. a repo with no commits ---"
git init -q "$WORK/s8-me"
cd "$WORK/s8-me"
check "8 on does not crash"                   "$OMA" on
check "8 status does not crash"               "$OMA" status
printf 'my rules in an empty repo\n' > AGENTS.md
check "8 sync does not crash"                 "$OMA" sync
check "8 status reports it as added"          sgrep "added    AGENTS.md"
check "8 file still on disk"                  grep -q 'empty repo' AGENTS.md
check "8 off does not crash"                  "$OMA" off
check "8 off takes the added file away"       nofile AGENTS.md
check "8 on brings it back"                   "$OMA" on
check "8 content came back intact"            grep -q 'empty repo' AGENTS.md
check "8 forget does not crash"               "$OMA" off --forget

echo "--- 9. status wording ---"
seed s9
printf 'team rules\n' > AGENTS.md
printf 'team claude notes\n' > CLAUDE.md
mkdir -p .claude/skills/teamskill
echo "team skill" > .claude/skills/teamskill/SKILL.md
git add -A && git commit -qm seed && git push -q
mine s9
check "9 off says off"                        sgrep "^off — "
"$OMA" on >/dev/null
check "9 fresh on reports zero files"         sgrep "^on — 0 files are yours"
printf 'my rules\n' > AGENTS.md
mkdir -p .claude/skills/mine
echo "my skill" > .claude/skills/mine/SKILL.md
rm CLAUDE.md
"$OMA" sync
check "9 counts three"                        sgrep "^on — 3 files are yours"
check "9 lists exactly three"                 scount 3
check "9 added label"                         sgrep "^  added    .claude/skills/mine/SKILL.md$"
check "9 edited label"                        sgrep "^  edited   AGENTS.md$"
check "9 deleted label"                       sgrep "^  deleted  CLAUDE.md$"
check "9 points at the store"                 sgrep "your files live in "
"$OMA" off >/dev/null
check "9 off says off"                        sgrep "^off — "
check "9 off says files are waiting"          sgrep "3 files waiting in your layer"

echo "--- 10. byte fidelity: no trailing newline, UTF-8 ---"
seed s10
printf 'team rules\n' > AGENTS.md
git add -A && git commit -qm seed && git push -q
mine s10
"$OMA" on >/dev/null
printf 'règles café ✓ 日本語 — no trailing newline' > AGENTS.md
mkdir -p .claude/skills/mine
printf 'μ skill ✓\n\ttabbed\r\ncrlf line' > .claude/skills/mine/SKILL.md
"$OMA" sync
cp AGENTS.md "$WORK/s10-agents-expected"
cp .claude/skills/mine/SKILL.md "$WORK/s10-skill-expected"
"$OMA" off >/dev/null
"$OMA" on >/dev/null
check "10 edited file byte-identical"         cmp -s AGENTS.md "$WORK/s10-agents-expected"
check "10 added file byte-identical"          cmp -s .claude/skills/mine/SKILL.md "$WORK/s10-skill-expected"
check "10 no trailing newline added"          bash -c 'test "$(tail -c1 AGENTS.md | xxd -p)" != "0a"'
check "10 still invisible to git"             gitclean

echo "pass: $PASS  fail: $FAILED"
test "$FAILED" -eq 0
