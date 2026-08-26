#!/usr/bin/env bash
# Regression suite for the adversarial-review findings (issue #226
# prototype): each scenario pins a fixed data-loss/leak bug.
# Run: bash tests/proto-switch-hardening.test.sh </dev/null
set -u
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t

OMA="$WORK/omakase2"
(cd "$ROOT" && go build -o "$OMA" ./cmd/omakase2) || { echo "FAIL build"; exit 1; }

PASS=0; FAILED=0
check() { local d="$1"; shift; if "$@" >/dev/null 2>&1; then PASS=$((PASS+1)); else FAILED=$((FAILED+1)); echo "FAIL: $d"; fi; }
checknot() { local d="$1"; shift; if "$@" >/dev/null 2>&1; then FAILED=$((FAILED+1)); echo "FAIL: $d"; else PASS=$((PASS+1)); fi; }

# newrepo <name>: bare origin + seed push + clone at $WORK/<name>
newrepo() {
  git init -q --bare "$WORK/$1-origin.git"
  git -C "$WORK/$1-origin.git" symbolic-ref HEAD refs/heads/main
  git clone -q "$WORK/$1-origin.git" "$WORK/$1-seed" 2>/dev/null
  ( cd "$WORK/$1-seed"
    printf 'team rules v1\n\nsection A\n\nsection B\n' > AGENTS.md
    mkdir -p .claude/skills/teamskill && echo "team skill" > .claude/skills/teamskill/SKILL.md
    echo "package main" > main.go
    git add -A && git commit -qm "team setup" && git push -q -u origin main )
  git clone -q "$WORK/$1-origin.git" "$WORK/$1"
}

echo "--- 1. commit leak: changes after on, no git event before commit ---"
export OMAKASE_STORE_DIR="$WORK/store1"; newrepo h1; cd "$WORK/h1"
"$OMA" on >/dev/null
echo "MY SECRET RULE" >> AGENTS.md
mkdir -p .claude/skills/mine && echo "my skill" > .claude/skills/mine/SKILL.md
echo "code" >> main.go
git add -A
git commit -qm "my work"
git push -q
check "1 commit lacks AGENTS.md"      bash -c '! git show --name-only --format= HEAD | grep -qx AGENTS.md'
check "1 commit lacks my skill"       bash -c '! git show --name-only --format= HEAD | grep -q skills/mine'
check "1 commit has the code"         bash -c 'git show --name-only --format= HEAD | grep -qx main.go'
check "1 origin AGENTS.md is teams"   bash -c 'git -C "$0/h1-seed" pull -q && ! grep -q "MY SECRET RULE" "$0/h1-seed/AGENTS.md"' "$WORK"
check "1 layer captured both"         test "$("$OMA" status | grep -cE '^  (added|edited)')" -eq 2

echo "--- 2. staged before on: index reset saves the commit ---"
export OMAKASE_STORE_DIR="$WORK/store2"; newrepo h2; cd "$WORK/h2"
echo "MY STAGED SECRET" >> AGENTS.md
git add -A
"$OMA" on >/dev/null
echo "code" >> main.go && git add main.go
git commit -qm "code only"
check "2 commit lacks AGENTS.md"      bash -c '! git show --name-only --format= HEAD | grep -qx AGENTS.md'
check "2 edit is mine now"            bash -c '"$0" status | grep -q "edited   AGENTS.md"' "$OMA"

echo "--- 3. git clean -xdf: trash keeps the only copy ---"
export OMAKASE_STORE_DIR="$WORK/store3"; newrepo h3; cd "$WORK/h3"
"$OMA" on >/dev/null
mkdir -p .claude/skills/mine && echo "IRREPLACEABLE" > .claude/skills/mine/SKILL.md
"$OMA" sync
git clean -xdfq
"$OMA" sync
check "3 trash holds the copy"        grep -q IRREPLACEABLE "$OMAKASE_STORE_DIR"/*/trash/.claude/skills/mine/SKILL.md

echo "--- 4. tracked steering under build/: not read as deletion ---"
export OMAKASE_STORE_DIR="$WORK/store4"; newrepo h4
( cd "$WORK/h4-seed" && mkdir -p build && echo "built steering" > build/CLAUDE.md && git add -A && git commit -qm b && git push -q )
cd "$WORK/h4" && git pull -q
"$OMA" on >/dev/null
check "4 no phantom deletion"         bash -c '! "$0" status | grep -q deleted' "$OMA"
check "4 file intact on disk"         test -f build/CLAUDE.md

echo "--- 5. double off: uncommitted work survives ---"
export OMAKASE_STORE_DIR="$WORK/store5"; newrepo h5; cd "$WORK/h5"
"$OMA" on >/dev/null && echo "mine" >> AGENTS.md && "$OMA" sync && "$OMA" off >/dev/null
echo "TEAM-INTENDED WORK" >> AGENTS.md
"$OMA" off >/dev/null
check "5 work survives second off"    grep -q "TEAM-INTENDED WORK" AGENTS.md

echo "--- 6. clone rename: layer follows via pointer file ---"
export OMAKASE_STORE_DIR="$WORK/store6"; newrepo h6; cd "$WORK/h6"
"$OMA" on >/dev/null && echo "mine" >> AGENTS.md && "$OMA" sync
cd "$WORK" && mv h6 h6-renamed && cd h6-renamed
check "6 still on after rename"       bash -c '"$0" status | grep -q "^on —"' "$OMA"
check "6 layer intact"                bash -c '"$0" status | grep -q "edited   AGENTS.md"' "$OMA"
"$OMA" off >/dev/null
check "6 off works after rename"      bash -c '! grep -q mine AGENTS.md'
"$OMA" on >/dev/null

echo "--- 7. gitignore metacharacters in a path: no leak ---"
export OMAKASE_STORE_DIR="$WORK/store7"; newrepo h7; cd "$WORK/h7"
"$OMA" on >/dev/null
mkdir -p '.claude/skills/note[1]' && echo "secret" > '.claude/skills/note[1]/SKILL.md'
"$OMA" sync
check "7 git status clean"            test "$(git status --porcelain | wc -l | tr -d ' ')" -eq 0
echo x >> main.go && git add -A && git commit -qm x
check "7 commit lacks the file"       bash -c '! git show --name-only --format= HEAD | grep -q note'

echo "--- 8. binary managed file: no crash, yours stands + note ---"
export OMAKASE_STORE_DIR="$WORK/store8"; newrepo h8
( cd "$WORK/h8-seed" && printf 'PNG\x00\x01team' > .claude/img.bin && git add -A && git commit -qm i && git push -q )
cd "$WORK/h8" && git pull -q
"$OMA" on >/dev/null
printf 'PNG\x00\x02mine' > .claude/img.bin && "$OMA" sync
( cd "$WORK/h8-seed" && printf 'PNG\x00\x03teamv2' > .claude/img.bin && git add -A && git commit -qm i2 && git push -q )
"$OMA" off >/dev/null && git pull -q
check "8 on succeeds with binary"     "$OMA" on
check "8 mine stands"                 grep -q mine .claude/img.bin
check "8 note shown"                  bash -c '"$0" status | grep -q "note:"' "$OMA"

echo "--- 9. conflict resolution: editing the file clears the note ---"
export OMAKASE_STORE_DIR="$WORK/store9"; newrepo h9; cd "$WORK/h9"
"$OMA" on >/dev/null
printf 'my rules v1\n\nsection A\n\nsection B\n' > AGENTS.md && "$OMA" sync
( cd "$WORK/h9-seed" && printf 'team rules CHANGED\n\nsection A\n\nsection B\n' > AGENTS.md && git add -A && git commit -qm c && git push -q )
"$OMA" off >/dev/null && git pull -q && "$OMA" on >/dev/null
check "9 conflict note present"       bash -c '"$0" status | grep -q "note: the team changed the same lines"' "$OMA"
printf 'my rules v2 taking theirs into account\n\nsection A\n\nsection B\n' > AGENTS.md
"$OMA" sync
check "9 note cleared by editing"     bash -c '! "$0" status | grep -q "note:"' "$OMA"

echo "--- 10. status is truthful with no git event ---"
export OMAKASE_STORE_DIR="$WORK/store10"; newrepo h10; cd "$WORK/h10"
"$OMA" on >/dev/null
echo "mine" >> AGENTS.md
check "10 status counts the edit"     bash -c '"$0" status | grep -q "1 file is yours"' "$OMA"
check "10 git clean after status"     test "$(git status --porcelain | wc -l | tr -d ' ')" -eq 0

echo "--- 11. refused pull: status carries the recipe ---"
export OMAKASE_STORE_DIR="$WORK/store11"; newrepo h11; cd "$WORK/h11"
"$OMA" on >/dev/null && printf 'mine\n\nsection A\n\nsection B\n' > AGENTS.md && "$OMA" sync
( cd "$WORK/h11-seed" && printf 'team rules v1\n\nsection A\n\nsection B extended\n' > AGENTS.md && git add -A && git commit -qm t && git push -q )
git fetch -q
check "11 status names the file"      bash -c '"$0" status | grep -q "the team has newer versions of: AGENTS.md"' "$OMA"
check "11 status carries recipe"      bash -c '"$0" status | grep -q "omakase off"' "$OMA"

echo "--- 12. removed worktree cannot wedge uninstall ---"
export OMAKASE_STORE_DIR="$WORK/store12"; newrepo h12; cd "$WORK/h12"
"$OMA" on >/dev/null
git worktree add -q "$WORK/h12-wt" -b wtb
( cd "$WORK/h12-wt" && "$OMA" on >/dev/null )
git worktree remove --force "$WORK/h12-wt"
check "12 forget succeeds"            "$OMA" off --forget
check "12 exclude block gone"         bash -c '! grep -q omakase .git/info/exclude 2>/dev/null'

echo "--- 13. corrupt store record: honest message ---"
export OMAKASE_STORE_DIR="$WORK/store13"; newrepo h13; cd "$WORK/h13"
"$OMA" on >/dev/null
echo 'not json' > "$OMAKASE_STORE_DIR"/*/omakase.json
OUT="$("$OMA" status 2>&1)"
check "13 names the real problem"     bash -c 'echo "$0" | grep -q "record of your files"' "$OUT"
checknot "13 not the wrong message"   bash -c 'echo "$0" | grep -q "inside a git repository"' "$OUT"

echo "--- 14. exec bit survives off/on ---"
export OMAKASE_STORE_DIR="$WORK/store14"; newrepo h14; cd "$WORK/h14"
"$OMA" on >/dev/null
mkdir -p .claude/hooks && printf '#!/bin/sh\necho hi\n' > .claude/hooks/mine.sh && chmod 755 .claude/hooks/mine.sh
"$OMA" sync && "$OMA" off >/dev/null && "$OMA" on >/dev/null
check "14 still executable"           test -x .claude/hooks/mine.sh

echo "--- 15. tracked in-repo hooksPath: refused cleanly ---"
export OMAKASE_STORE_DIR="$WORK/store15"; newrepo h15; cd "$WORK/h15"
mkdir -p .githooks && git config core.hooksPath .githooks
OUT="$("$OMA" on 2>&1)"; RC=$?
check "15 on refuses"                 test "$RC" -ne 0
check "15 message is instruction"     bash -c 'echo "$0" | grep -q "team files"' "$OUT"
check "15 nothing written in tree"    test "$(git status --porcelain | wc -l | tr -d ' ')" -eq 0

echo "--- 16. CRLF checkout: pristine repo is not self-captured ---"
export OMAKASE_STORE_DIR="$WORK/store16"; newrepo h16
( cd "$WORK/h16-seed" && printf '* text=auto\n' > .gitattributes && git add -A && git commit -qm a && git push -q )
git clone -q -c core.autocrlf=true "$WORK/h16-origin.git" "$WORK/h16-crlf"
cd "$WORK/h16-crlf"
"$OMA" on >/dev/null
check "16 zero files captured"        bash -c '"$0" status | grep -q "0 files are yours"' "$OMA"

echo "--- 17. case-only rename (case-insensitive FS): notes survive ---"
export OMAKASE_STORE_DIR="$WORK/store17"; newrepo h17; cd "$WORK/h17"
"$OMA" on >/dev/null
mv AGENTS.md tmp$$ && mv tmp$$ Agents.md
printf 'team rules v1\nHOURS OF NOTES\n' > Agents.md
git checkout -q -b feat
check "17 notes file survives"        grep -q "HOURS OF NOTES" Agents.md

echo "pass: $PASS  fail: $FAILED"
test "$FAILED" -eq 0
