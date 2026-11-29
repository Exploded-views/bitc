#!/bin/sh
# gofmt-check_test.sh: self-check of gofmt-check.sh in a throwaway git repo.
set -eu
chk=$(cd "$(dirname "$0")" && pwd)/gofmt-check.sh
t=$(mktemp -d); trap 'rm -rf "$t"' EXIT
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
want 2 "$t/plain"
echo "gofmt-check_test: ok"
