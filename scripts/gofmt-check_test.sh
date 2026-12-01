#!/bin/sh
# gofmt-check_test.sh: self-check of gofmt-check.sh in a throwaway git repo.
set -eu
chk=$(cd "$(dirname "$0")" && pwd)/gofmt-check.sh
t=$(mktemp -d); trap 'rm -rf "$t"' EXIT
# git must not look above the temp dir: when TMPDIR sits inside a git work tree, the plain dir (G4)
# would otherwise count as part of that outer repo and the case would go falsely red.
export GIT_CEILING_DIRECTORIES=$t
g() { git -C "$t/r" -c user.name=t -c user.email=t@example.invalid -c commit.gpgsign=false "$@"; }
# want CODE DIR: gofmt-check.sh DIR exits CODE
want() {
  code=$1 dir=$2; rc=0
  sh "$chk" "$dir" >"$t/out" 2>&1 || rc=$?
  [ "$rc" = "$code" ] || { echo "FAIL: gofmt-check.sh $dir: exit $rc, want $code"; cat "$t/out"; exit 1; }
}
has() { grep -q -- "$1" "$t/out" || { echo "FAIL: output lacks $1"; cat "$t/out"; exit 1; }; }
hasnt() { ! grep -q -- "$1" "$t/out" || { echo "FAIL: output has $1"; cat "$t/out"; exit 1; }; }
mkdir "$t/r" "$t/plain"
g init -q -b main
printf 'package p\n\nfunc g() {}\n' >"$t/r/good.go"
printf 'package p\n\nfunc f(){}\n' >"$t/r/bad.go"
g add good.go bad.go

# G1: a tracked badly formatted file is named; the clean one is not
want 1 "$t/r"; has '^gofmt: bad.go$'; hasnt 'good.go'

# G2: only the clean file tracked
g rm -q --cached bad.go; rm "$t/r/bad.go"
want 0 "$t/r"; has '^gofmt-check: clean$'

# G3: an untracked badly formatted file is ignored
printf 'package p\n\nfunc h(){}\n' >"$t/r/untracked.go"
want 0 "$t/r"; has '^gofmt-check: clean$'

# G4: not a git work tree
want 2 "$t/plain"; has '^gofmt-check: not a readable git work tree$'

# k DIR ARGS...: git in another throwaway repo
k() { d=$1; shift; git -C "$d" -c user.name=t -c user.email=t@example.invalid -c commit.gpgsign=false "$@"; }

# G5: a tracked file with a syntax error makes gofmt fail
mkdir "$t/r5"; k "$t/r5" init -q -b main
printf 'package p\n\nfunc (\n' >"$t/r5/syn.go"; k "$t/r5" add syn.go
want 2 "$t/r5"; has '^gofmt-check: gofmt failed$'

# G6: no tracked Go file at all is clean
mkdir "$t/r6"; k "$t/r6" init -q -b main
printf 'x\n' >"$t/r6/notes.txt"; k "$t/r6" add notes.txt
want 0 "$t/r6"; has '^gofmt-check: clean$'

# G7: a tracked Go file deleted but not staged is named
mkdir "$t/r7"; k "$t/r7" init -q -b main
printf 'package p\n\nfunc g() {}\n' >"$t/r7/gone.go"; k "$t/r7" add gone.go
rm "$t/r7/gone.go"
want 2 "$t/r7"; has '^gofmt-check: tracked file missing from the work tree: gone.go$'
echo "gofmt-check_test: ok"
