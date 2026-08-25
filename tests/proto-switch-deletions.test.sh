#!/usr/bin/env bash
# Deletion semantics for the v2 switch prototype: what happens when the
# user removes steering files while the layer is on — including the
# resurrection a pull causes, and the conversions between edited,
# deleted and added.
# Run: bash tests/proto-switch-deletions.test.sh </dev/null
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

# --- scenario fixtures ---

# setup <name>: a fresh origin, a seed clone standing in for the team,
# and our clone. Each scenario gets its own store so the layer of one
# never leaks into the next.
setup() {
  local n="$1"
  export OMAKASE_STORE_DIR="$WORK/$n/store"
  git init -q --bare "$WORK/$n/origin.git"
  git clone -q "$WORK/$n/origin.git" "$WORK/$n/seed" 2>/dev/null
  export SEED="$WORK/$n/seed"
  cd "$SEED"
  printf 'team rules v1\n\nsection A\n\nsection B\n' > AGENTS.md
  printf 'team claude v1\n\nrule one\n\nrule two\n' > CLAUDE.md
  mkdir -p .claude/skills/teamskill
  echo "team skill" > .claude/skills/teamskill/SKILL.md
  echo "team notes" > .claude/skills/teamskill/NOTES.md
  echo "package main" > main.go
  git add -A && git commit -qm "team setup" && git push -q
  git clone -q "$WORK/$n/origin.git" "$WORK/$n/me"
  cd "$WORK/$n/me"
  export ME="$(git rev-parse --show-toplevel)"
  cd "$ME"
}

# team_push <msg>: the team commits what is in $SEED and publishes it.
team_push() {
  git -C "$SEED" add -A || return 1
  git -C "$SEED" commit -qm "$1" || return 1
  git -C "$SEED" pull -q --rebase || return 1
  git -C "$SEED" push -q
}

# kind_is <path> <kind>: the store records this path with this kind.
kind_is() {
  cat "$OMAKASE_STORE_DIR"/*/omakase.json 2>/dev/null | tr -d ' \n' | grep -q "\"$1\":{\"kind\":\"$2\"}"
}
# in_layer <path>: the store has any entry for this path.
in_layer() {
  cat "$OMAKASE_STORE_DIR"/*/omakase.json 2>/dev/null | tr -d ' \n' | grep -q "\"$1\":{\"kind\""
}
status_line() { # status_line <kind> <path>
  "$OMA" status | grep -qE "^  $1 +$(printf '%s' "$2" | sed 's/[.[\*^$]/\\&/g')\$"
}
git_clean() { test -z "$(git status --porcelain)"; }

# ---------------------------------------------------------------------
echo "-- 1: delete a team steering file while on"
setup s1
"$OMA" on >/dev/null
rm CLAUDE.md
"$OMA" sync

check "1 file gone from disk"        bash -c '! test -e CLAUDE.md'
check "1 git sees nothing"           git_clean
check "1 status says deleted"        status_line deleted CLAUDE.md
check "1 store records deleted"      kind_is CLAUDE.md deleted
check "1 skip-worktree set"          bash -c 'git ls-files -v CLAUDE.md | grep -q "^S"'

echo "code change" >> main.go
git add -A >/dev/null 2>&1
git commit -qm "code work"
checknot "1 commit skips the deletion" bash -c 'git show --name-only --format= HEAD | grep -q "^CLAUDE.md$"'
check "1 HEAD still has the file"    bash -c 'git ls-tree -r --name-only HEAD | grep -q "^CLAUDE.md$"'
check "1 push succeeds"              git push -q
check "1 origin still has the file"  bash -c 'git -C "$SEED" pull -q && test -f "$SEED/CLAUDE.md"'

# ---------------------------------------------------------------------
echo "-- 2: a team update to the deleted file (resurrection)"
printf 'team claude v2\n\nrule one\n\nrule two\n' > "$SEED/CLAUDE.md"
team_push "team updates CLAUDE.md"
cd "$ME"
check "2 pull succeeds"              git pull -q
check "2 file re-deleted by hook"    bash -c '! test -e CLAUDE.md'
check "2 deletion entry persists"    kind_is CLAUDE.md deleted
check "2 git still sees nothing"     git_clean
check "2 team version did advance"   bash -c 'git show HEAD:CLAUDE.md | grep -q "team claude v2"'

# the pull really does put the file back on disk — prove the hook is what
# takes it off again, by pulling once with the hook moved aside.
mv .git/hooks/post-merge "$WORK/s1/post-merge.off"
printf 'team claude v2b\n\nrule one\n\nrule two\n' > "$SEED/CLAUDE.md"
team_push "team updates CLAUDE.md again"
cd "$ME"
check "2 hookless pull succeeds"     git pull -q
check "2 hookless pull resurrects"   test -f CLAUDE.md
check "2 resurrection is team's"     grep -q "team claude v2b" CLAUDE.md
check "2 resurrection hidden in git" git_clean
mv "$WORK/s1/post-merge.off" .git/hooks/post-merge
"$OMA" sync
check "2 sync takes it off again"    bash -c '! test -e CLAUDE.md'
check "2 entry survives the round"   kind_is CLAUDE.md deleted

# ---------------------------------------------------------------------
echo "-- 3: repeated pulls with further team updates"
for v in v3 v4; do
  printf 'team claude %s\n\nrule one\n\nrule two\n' "$v" > "$SEED/CLAUDE.md"
  team_push "team updates CLAUDE.md $v"
  cd "$ME"
  check "3 pull succeeds ($v)"       git pull -q
  check "3 still deleted ($v)"       bash -c '! test -e CLAUDE.md'
  check "3 entry still deleted ($v)" kind_is CLAUDE.md deleted
  check "3 git clean ($v)"           git_clean
done
check "3 only one layer entry"       test "$("$OMA" status | grep -cE '^  (added|edited|deleted)')" -eq 1

# Putting the team's exact bytes back is indistinguishable from a pull
# resurrection, so it is re-deleted. Restoring a deleted file for real
# means `omakase off`. Known gap, recorded here so it stays deliberate.
git show HEAD:CLAUDE.md > CLAUDE.md
"$OMA" sync
check "3 exact re-creation re-deleted" bash -c '! test -e CLAUDE.md'
check "3 entry unchanged after that" kind_is CLAUDE.md deleted

# ---------------------------------------------------------------------
echo "-- 4: re-create a deleted file with your own content"
setup s4
"$OMA" on >/dev/null
rm AGENTS.md
"$OMA" sync
check "4 recorded deleted first"     kind_is AGENTS.md deleted

printf 'my rules\n\nsection A\n\nsection B\n' > AGENTS.md
"$OMA" sync
check "4 converted to edited"        kind_is AGENTS.md edited
check "4 status says edited"         status_line edited AGENTS.md
checknot "4 no deleted entry left"   kind_is AGENTS.md deleted
check "4 my content on disk"         grep -q "my rules" AGENTS.md
check "4 git sees nothing"           git_clean
check "4 base is the team version"   grep -q "team rules v1" "$OMAKASE_STORE_DIR"/*/base/AGENTS.md
check "4 ours is my version"         grep -q "my rules" "$OMAKASE_STORE_DIR"/*/ours/AGENTS.md

# a non-overlapping team change to the same file merges on off/pull/on
printf 'team rules v1\n\nsection A\n\nsection B\nteam appended line\n' > "$SEED/AGENTS.md"
team_push "team appends to AGENTS.md"
cd "$ME"
"$OMA" off >/dev/null
check "4 off shows team content"     grep -q "team rules v1" AGENTS.md
check "4 pull while off"             git pull -q
"$OMA" on >/dev/null
check "4 merge kept my line"         grep -q "my rules" AGENTS.md
check "4 merge took team line"       grep -q "team appended line" AGENTS.md
check "4 merged, git clean"          git_clean
checknot "4 no conflict notice"      bash -c '"$0" status | grep -q "note:"' "$OMA"

# ---------------------------------------------------------------------
echo "-- 5: an edited file you then delete"
setup s5
"$OMA" on >/dev/null
printf 'my claude\n\nrule one\n\nrule two\n' > CLAUDE.md
"$OMA" sync
check "5 recorded edited first"      kind_is CLAUDE.md edited
check "5 ours written"               test -f "$OMAKASE_STORE_DIR"/*/ours/CLAUDE.md

rm CLAUDE.md
"$OMA" sync
check "5 converted to deleted"       kind_is CLAUDE.md deleted
checknot "5 no edited entry left"    kind_is CLAUDE.md edited
check "5 status says deleted"        status_line deleted CLAUDE.md
checknot "5 status not edited"       status_line edited CLAUDE.md
checknot "5 stored ours discarded"   bash -c 'test -f "$0"/*/ours/CLAUDE.md' "$OMAKASE_STORE_DIR"
checknot "5 stored base discarded"   bash -c 'test -f "$0"/*/base/CLAUDE.md' "$OMAKASE_STORE_DIR"
check "5 git sees nothing"           git_clean

"$OMA" off >/dev/null
check "5 off restores team file"     grep -q "team claude v1" CLAUDE.md
check "5 off leaves git clean"       git_clean

# ---------------------------------------------------------------------
echo "-- 6: delete a file of your own"
setup s6
"$OMA" on >/dev/null
mkdir -p .claude/skills/mine
echo "my skill" > .claude/skills/mine/SKILL.md
"$OMA" sync
check "6 recorded added"             kind_is ".claude/skills/mine/SKILL.md" added
check "6 exclude line present"       bash -c 'grep -q "mine/SKILL.md" .git/info/exclude'

rm .claude/skills/mine/SKILL.md
"$OMA" sync
checknot "6 dropped from the layer"  in_layer ".claude/skills/mine/SKILL.md"
check "6 layer is empty"             test "$("$OMA" status | grep -cE '^  (added|edited|deleted)')" -eq 0
check "6 git sees nothing"           git_clean
checknot "6 exclude line gone"       bash -c 'grep -q "mine/SKILL.md" .git/info/exclude'

"$OMA" off >/dev/null
check "6 off: still gone"            bash -c '! test -e .claude/skills/mine/SKILL.md'
"$OMA" on >/dev/null
check "6 on: does not come back"     bash -c '! test -e .claude/skills/mine/SKILL.md'
check "6 on: layer still empty"      test "$("$OMA" status | grep -cE '^  (added|edited|deleted)')" -eq 0

# ---------------------------------------------------------------------
echo "-- 7: delete a whole managed directory"
setup s7
"$OMA" on >/dev/null
rm -rf .claude/skills/teamskill
"$OMA" sync
check "7 SKILL.md deleted"           kind_is ".claude/skills/teamskill/SKILL.md" deleted
check "7 NOTES.md deleted"           kind_is ".claude/skills/teamskill/NOTES.md" deleted
check "7 directory gone"             bash -c '! test -e .claude/skills/teamskill'
check "7 git sees nothing"           git_clean
check "7 status lists two"           test "$("$OMA" status | grep -cE '^  deleted')" -eq 2

"$OMA" off >/dev/null
check "7 off restores SKILL.md"      bash -c 'grep -q "team skill" .claude/skills/teamskill/SKILL.md'
check "7 off restores NOTES.md"      bash -c 'grep -q "team notes" .claude/skills/teamskill/NOTES.md'
check "7 off leaves git clean"       git_clean

# ---------------------------------------------------------------------
echo "-- 8: deleting while off is an ordinary git change"
setup s8
"$OMA" on >/dev/null
"$OMA" off >/dev/null
rm CLAUDE.md
check "8 git shows the deletion"     bash -c 'git status --porcelain | grep -q "^ D CLAUDE.md$"'
"$OMA" sync
check "8 sync leaves it deleted"     bash -c '! test -e CLAUDE.md'
check "8 sync still shows in git"    bash -c 'git status --porcelain | grep -q "^ D CLAUDE.md$"'
checknot "8 nothing entered layer"   in_layer CLAUDE.md
checknot "8 no skip-worktree bit"    bash -c 'git ls-files -v CLAUDE.md | grep -q "^S"'
check "8 git checkout restores it"   git checkout -- CLAUDE.md
check "8 restored team content"      grep -q "team claude v1" CLAUDE.md
check "8 git clean again"            git_clean

# ---------------------------------------------------------------------
echo "-- 9: the team deletes the file you had deleted"
setup s9
"$OMA" on >/dev/null
rm CLAUDE.md
"$OMA" sync
git -C "$SEED" rm -q CLAUDE.md
team_push "team removes CLAUDE.md"
cd "$ME"
check "9 pull succeeds"              git pull -q
check "9 file absent"                bash -c '! test -e CLAUDE.md'
check "9 gone from HEAD too"         bash -c '! git ls-tree -r --name-only HEAD | grep -q "^CLAUDE.md$"'
check "9 git sees nothing"           git_clean
# KNOWN-BUG: the layer entry outlives the team file. capture only clears
# entries that are gone from disk and HEAD when the kind is added or
# edited (engine.go, "Layer entries whose path is gone from both disk and
# HEAD"); a deleted kind falls through, so the entry is permanent. status
# then counts a file that no longer exists on either side, and while off
# says "1 file waiting in your layer; `omakase on` brings them back".
# Repro: on; rm CLAUDE.md; sync; team `git rm CLAUDE.md`; pull; status.
check "9 KNOWN-BUG: stale entry stays" kind_is CLAUDE.md deleted
check "9 KNOWN-BUG: status counts it"  test "$("$OMA" status | grep -cE '^  deleted')" -eq 1
"$OMA" off >/dev/null
check "9 off: file stays absent"     bash -c '! test -e CLAUDE.md'
check "9 off: git clean"             git_clean

echo "pass: $PASS  fail: $FAILED"
test "$FAILED" -eq 0
