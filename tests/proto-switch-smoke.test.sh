#!/usr/bin/env bash
# Smoke test for the v2 switch prototype: the full user story on a real
# origin + clone pair. Run: bash tests/proto-switch-smoke.test.sh </dev/null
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

# --- team origin ---
git init -q --bare "$WORK/origin.git"
git clone -q "$WORK/origin.git" "$WORK/seed"
cd "$WORK/seed"
printf 'team rules v1\n\nsection A\n\nsection B\n' > AGENTS.md
mkdir -p .claude/skills/teamskill
echo "team skill" > .claude/skills/teamskill/SKILL.md
echo "package main" > main.go
git add -A && git commit -qm "team setup" && git push -q

# --- our clone ---
git clone -q "$WORK/origin.git" "$WORK/me"
cd "$WORK/me"

"$OMA" on >/dev/null
ME_ROOT="$(git rev-parse --show-toplevel)"
check "on registers"            grep -q "\"$ME_ROOT\": true" "$OMAKASE_STORE_DIR"/*/omakase.json

# add own skill, edit team file, delete team skill
mkdir -p .claude/skills/mine
echo "my skill" > .claude/skills/mine/SKILL.md
printf 'my rules\n\nsection A\n\nsection B\n' > AGENTS.md
rm -rf .claude/skills/teamskill
echo "code change" >> main.go
"$OMA" sync

check "git sees only code change" test "$(git status --porcelain | grep -cv 'main.go')" -eq 0
check "layer holds 3 files"       test "$("$OMA" status | grep -cE '^  (added|edited|deleted)')" -eq 3

# commit + push carries only code
git add -A >/dev/null 2>&1
git commit -qm "code work"
git push -q
check "pushed AGENTS.md is team's" bash -c 'git -C "$0/seed" pull -q && grep -q "team rules v1" "$0/seed/AGENTS.md"' "$WORK"
check "pushed tree lacks my skill" bash -c '! test -e "$0/seed/.claude/skills/mine"' "$WORK"
check "team skill still in origin" test -f "$WORK/seed/.claude/skills/teamskill/SKILL.md"

# team updates an unrelated file; we pull while ON
cd "$WORK/seed"
echo "more team docs" > CLAUDE.md
git add -A && git commit -qm "team adds CLAUDE.md" && git push -q
cd "$WORK/me"
check "pull while on succeeds"   git pull -q
check "my AGENTS.md intact"      grep -q "my rules" AGENTS.md
check "my skill intact"          test -f .claude/skills/mine/SKILL.md
check "team skill still deleted" bash -c '! test -e .claude/skills/teamskill'
check "new team file arrived"    grep -q "more team docs" CLAUDE.md

# team updates the file we DELETED -> resurrection must be undone by hook
cd "$WORK/seed"
echo "team skill v2" > .claude/skills/teamskill/SKILL.md
git add -A && git commit -qm "team updates their skill" && git push -q
cd "$WORK/me"
git pull -q 2>/dev/null
check "resurrected file re-deleted" bash -c '! test -e .claude/skills/teamskill/SKILL.md'

# team updates the file we EDITED -> pull refuses (fail closed) -> off/pull/on merges
cd "$WORK/seed"
printf 'team rules v1\n\nsection A\n\nsection B\nteam appended line\n' > AGENTS.md
git add -A && git commit -qm "team edits AGENTS.md" && git push -q
cd "$WORK/me"
checknot "pull refused on edited overlap" git pull -q 2>/dev/null
"$OMA" off >/dev/null
check "off = team content"       grep -q "team rules v1" AGENTS.md
check "off removes my skill"     bash -c '! test -e .claude/skills/mine'
check "off restores team skill"  test -e .claude/skills/teamskill/SKILL.md
check "pull works while off"     git pull -q
"$OMA" on >/dev/null
check "on merges team line in"   grep -q "team appended line" AGENTS.md
check "on keeps my line"         grep -q "my rules" AGENTS.md

# team edits the SAME line we edited -> conflict -> ours stands + notice
cd "$WORK/seed"
git pull -q
printf 'team rules v2 final\n\nsection A\n\nsection B\nteam appended line\n' > AGENTS.md
git add -A && git commit -qm "team rewrites line 1" && git push -q
cd "$WORK/me"
"$OMA" off >/dev/null && git pull -q && "$OMA" on >/dev/null
check "conflict: mine stands"    grep -q "my rules" AGENTS.md
checknot "conflict: theirs line1 not taken" grep -q "team rules v2 final" AGENTS.md
check "conflict: notice shown"   bash -c '"$0" status | grep -q "note:"' "$OMA"

# off -> working copy identical to a fresh clone
"$OMA" off >/dev/null
git clone -q "$WORK/origin.git" "$WORK/fresh"
check "off equals fresh clone"   diff -r --exclude=.git "$WORK/me" "$WORK/fresh"
"$OMA" on >/dev/null

echo "pass: $PASS  fail: $FAILED"
test "$FAILED" -eq 0
