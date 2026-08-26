#!/usr/bin/env bash
# Branch + worktree tests for the v2 switch prototype: does the personal
# layer survive branch switches, branch creation, and a second worktree?
# Run: bash tests/proto-switch-branches.test.sh </dev/null
set -u
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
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

# Steering content is multi-line so that an edit at the top and a team
# change at the bottom merge cleanly.
team_agents() { printf 'HEADER team\na1\na2\na3\na4\na5\na6\nFOOTER team\n'; }
mine_agents() { printf 'HEADER mine\na1\na2\na3\na4\na5\na6\nFOOTER team\n'; }
diverge_agents() { printf 'HEADER team\na1\na2\na3\na4\na5\na6\nFOOTER v2\n'; }

# --- team origin with four branches ---
git init -q --bare "$WORK/origin.git"
git -C "$WORK/origin.git" symbolic-ref HEAD refs/heads/main
git clone -q "$WORK/origin.git" "$WORK/seed" 2>/dev/null
cd "$WORK/seed"
team_agents > AGENTS.md
mkdir -p .claude/skills/teamskill
echo "team skill" > .claude/skills/teamskill/SKILL.md
echo "package main" > main.go
git add -A && git commit -qm "team setup" && git push -q -u origin main

# twin: same steering files byte for byte, different code
git switch -q -c twin
echo "// twin code" >> main.go
git add -A && git commit -qm "twin code" && git push -q -u origin twin

# diverge: team changed the tail of AGENTS.md
git switch -q main && git switch -q -c diverge
diverge_agents > AGENTS.md
git add -A && git commit -qm "team edits AGENTS.md tail" && git push -q -u origin diverge

# noagents: this branch has no AGENTS.md at all
git switch -q main && git switch -q -c noagents
git rm -q AGENTS.md
git commit -qm "branch without AGENTS.md" && git push -q -u origin noagents
git switch -q main

# clone_me <name> — a fresh clone with local branches for every remote one
clone_me() {
  git clone -q "$WORK/origin.git" "$WORK/$1"
  git -C "$WORK/$1" branch -q twin origin/twin
  git -C "$WORK/$1" branch -q diverge origin/diverge
  git -C "$WORK/$1" branch -q noagents origin/noagents
}

# make_layer — from an ON checkout: edit a team file, add one of ours,
# delete a team file.
make_layer() {
  mine_agents > AGENTS.md
  mkdir -p .claude/skills/mine
  echo "my skill" > .claude/skills/mine/SKILL.md
  rm -rf .claude/skills/teamskill
  "$OMA" sync
}

layer_intact() { # asserts the three layer facts on disk
  grep -q "HEADER mine" AGENTS.md \
    && test -f .claude/skills/mine/SKILL.md \
    && ! test -e .claude/skills/teamskill/SKILL.md
}

sjson() { ls "$OMAKASE_STORE_DIR"/*/omakase.json; }

echo "--- 1. branch switch while ON, steering identical across branches ---"
export OMAKASE_STORE_DIR="$WORK/store1"
clone_me c1
cd "$WORK/c1"
"$OMA" on >/dev/null
make_layer
check "1 layer holds 3 files" test "$("$OMA" status | grep -cE '^  (added|edited|deleted)')" -eq 3
OUT="$(git switch -q twin 2>&1)"
check "1 switch to twin succeeds" test "$?" -eq 0
check "1 switch prints nothing (hooks silent)" test -z "$OUT"
check "1 on twin branch"          test "$(git rev-parse --abbrev-ref HEAD)" = twin
check "1 edit survives"           grep -q "HEADER mine" AGENTS.md
check "1 added file survives"     test -f .claude/skills/mine/SKILL.md
check "1 deletion survives"       bash -c '! test -e .claude/skills/teamskill/SKILL.md'
check "1 team code change arrived" grep -q "twin code" main.go
check "1 git sees no steering change" test "$(git status --porcelain | wc -l | tr -d ' ')" -eq 0
check "1 still on"                bash -c '"$0" status | grep -q "^on —"' "$OMA"
OUT="$(git switch -q main 2>&1)"
check "1 switch back silent"      test -z "$OUT"
check "1 layer intact back on main" layer_intact

echo "--- 2. branch switch while ON onto a branch that changed an edited file ---"
export OMAKASE_STORE_DIR="$WORK/store2"
clone_me c2
cd "$WORK/c2"
"$OMA" on >/dev/null
make_layer
checknot "2 switch refused (fail closed)" git switch -q diverge
check "2 still on main"            test "$(git rev-parse --abbrev-ref HEAD)" = main
check "2 layer untouched by refusal" layer_intact
"$OMA" off >/dev/null
check "2 off = team content"       grep -q "HEADER team" AGENTS.md
check "2 switch works while off"   git switch -q diverge
"$OMA" on >/dev/null
check "2 merge keeps my line"      grep -q "HEADER mine" AGENTS.md
check "2 merge takes their line"   grep -q "FOOTER v2" AGENTS.md
check "2 no conflict notice"       bash -c '! "$0" status | grep -q "note:"' "$OMA"
check "2 added file back"          test -f .claude/skills/mine/SKILL.md
check "2 deletion back"            bash -c '! test -e .claude/skills/teamskill/SKILL.md'
check "2 git clean after remerge"  test "$(git status --porcelain | wc -l | tr -d ' ')" -eq 0

echo "--- 3. branch where the team file does not exist ---"
export OMAKASE_STORE_DIR="$WORK/store3"
clone_me c3
cd "$WORK/c3"
"$OMA" on >/dev/null
make_layer
"$OMA" off >/dev/null
check "3 switch to noagents while off" git switch -q noagents
check "3 team really has no AGENTS.md" bash -c '! test -e AGENTS.md'
"$OMA" on >/dev/null
check "3 my AGENTS.md stands"      grep -q "HEADER mine" AGENTS.md
checknot "3 AGENTS.md not tracked here" git ls-files --error-unmatch AGENTS.md
check "3 git ignores my AGENTS.md" bash -c '! git status --porcelain | grep -q AGENTS.md'
check "3 exclude covers it"        grep -q '^/AGENTS.md$' .git/info/exclude
check "3 rest of layer intact"     bash -c 'test -f .claude/skills/mine/SKILL.md && ! test -e .claude/skills/teamskill/SKILL.md'
BACK_OUT="$(git switch -q main 2>&1)"; BACK_RC=$?
check "3 switch back to main succeeds" test "$BACK_RC" -eq 0
check "3 switch back silent"       test -z "$BACK_OUT"
# FIXED (was KNOWN-BUG): git clobbers the ignored personal file on the
# switch back, but hook syncs no longer read a git-made "disk == team"
# state as the user giving the file up — the store keeps the copy and
# stamp re-applies the edit.
check "3 edit survives returning to main" grep -q "HEADER mine" AGENTS.md
check "3 layer entry kept" bash -c '"$0" status | grep -q "edited   AGENTS.md"' "$OMA"
check "3 stored copy kept" bash -c 'test -e "$OMAKASE_STORE_DIR"/*/ours/AGENTS.md'

echo "--- 4. second worktree: mode is per checkout ---"
export OMAKASE_STORE_DIR="$WORK/store4"
clone_me c4
cd "$WORK/c4"
"$OMA" on >/dev/null
make_layer
WT="$WORK/c4-wt"
WT_OUT="$(git worktree add -q "$WT" -b wtbranch 2>&1)"
check "4 worktree add succeeds"    test -d "$WT"
check "4 worktree add silent"      test -z "$WT_OUT"
cd "$WT"
check "4 worktree starts off"      bash -c '"$0" status | grep -q "^off —"' "$OMA"
check "4 worktree has team AGENTS.md" grep -q "HEADER team" AGENTS.md
check "4 worktree lacks my file"   bash -c '! test -e .claude/skills/mine'
check "4 worktree has team skill"  test -f .claude/skills/teamskill/SKILL.md
check "4 worktree git clean"       test "$(git status --porcelain | wc -l | tr -d ' ')" -eq 0
(cd "$WORK/c4" && "$OMA" status) | grep -q "^on —"
check "4 main checkout still on"   test "$?" -eq 0
"$OMA" on >/dev/null
check "4 layer stamps in worktree" layer_intact
check "4 both checkouts recorded on" bash -c 'test -f "$(git rev-parse --git-common-dir)/omakase-on" && ls "$(git rev-parse --git-common-dir)"/worktrees/*/omakase-on >/dev/null' 
check "4 worktree git clean while on" test "$(git status --porcelain | wc -l | tr -d ' ')" -eq 0
"$OMA" off >/dev/null
check "4 worktree off = team state" bash -c 'grep -q "HEADER team" AGENTS.md && ! test -e .claude/skills/mine && test -f .claude/skills/teamskill/SKILL.md'
cd "$WORK/c4"
check "4 main checkout still on after wt off" bash -c '"$0" status | grep -q "^on —"' "$OMA"
check "4 main checkout layer intact" layer_intact
# FIXED (was KNOWN-BUG): the exclude block is shared across worktrees,
# so off in one worktree keeps it while any checkout is still on.
check "4 main checkout git still clean" test "$(git status --porcelain | wc -l | tr -d ' ')" -eq 0
check "4 exclude block kept for main checkout" grep -q "omakase" .git/info/exclude
check "4 no leak into a commit" bash -c '
  echo "more code" >> main.go
  git add -A >/dev/null 2>&1
  git commit -qm "routine code commit"
  ! git show --name-only --format= HEAD | grep -q "^.claude/skills/mine/SKILL.md$"'

echo "--- 5. deletion across a branch switch ---"
export OMAKASE_STORE_DIR="$WORK/store5"
clone_me c5
cd "$WORK/c5"
"$OMA" on >/dev/null
rm -rf .claude/skills/teamskill
"$OMA" sync
check "5 deletion recorded"        bash -c 'grep -A1 "\"\.claude/skills/teamskill/SKILL\.md\"" "$1" | grep -q "\"kind\": \"deleted\""' _ "$(sjson)"
check "5 skip-worktree set"        bash -c 'git ls-files -v .claude/skills/teamskill/SKILL.md | grep -q "^S"'
check "5 switch to twin"           git switch -q twin
check "5 file still gone"          bash -c '! test -e .claude/skills/teamskill/SKILL.md'
check "5 deletion still recorded"  bash -c 'grep -A1 "\"\.claude/skills/teamskill/SKILL\.md\"" "$1" | grep -q "\"kind\": \"deleted\""' _ "$(sjson)"
check "5 git sees no deletion"     test "$(git status --porcelain | wc -l | tr -d ' ')" -eq 0
check "5 switch back to main"      git switch -q main
check "5 file still gone on main"  bash -c '! test -e .claude/skills/teamskill/SKILL.md'
"$OMA" off >/dev/null
check "5 off restores team skill"  test -f .claude/skills/teamskill/SKILL.md

echo "--- 6. branch creation while ON ---"
export OMAKASE_STORE_DIR="$WORK/store6"
clone_me c6
cd "$WORK/c6"
"$OMA" on >/dev/null
make_layer
NEW_OUT="$(git switch -q -c newbranch 2>&1)"
check "6 branch create succeeds"   test "$(git rev-parse --abbrev-ref HEAD)" = newbranch
check "6 branch create silent"     test -z "$NEW_OUT"
check "6 layer intact"             layer_intact
check "6 still on"                 bash -c '"$0" status | grep -q "^on —"' "$OMA"
check "6 git clean"                test "$(git status --porcelain | wc -l | tr -d ' ')" -eq 0
check "6 layer still 3 files"      test "$("$OMA" status | grep -cE '^  (added|edited|deleted)')" -eq 3
check "6 commit on new branch carries no steering" bash -c '
  echo "work" >> main.go
  git add -A >/dev/null 2>&1
  git commit -qm "code on new branch"
  test "$(git show --name-only --format= HEAD | tr -d " ")" = "main.go"'

echo "pass: $PASS  fail: $FAILED"
test "$FAILED" -eq 0
