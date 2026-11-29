#!/bin/sh
# gofmt-check.sh DIR: gofmt -l over the git-tracked *.go files of the repo at DIR (untracked files are
# ignored). Prints "gofmt: <path>" per unformatted file and exits 1; exits 0 with "gofmt-check: clean"
# when none; exits 2 when DIR is not a readable git work tree or gofmt is missing, or when a tracked
# Go file is missing from the work tree.
set -u
[ $# = 1 ] || { echo "usage: gofmt-check.sh DIR"; exit 2; }
command -v gofmt >/dev/null 2>&1 || { echo "gofmt-check: gofmt not found"; exit 2; }
cd "$1" 2>/dev/null && [ "$(git rev-parse --is-inside-work-tree 2>/dev/null)" = true ] ||
  { echo "gofmt-check: not a readable git work tree"; exit 2; }
t=$(mktemp -d) || exit 2; trap 'rm -rf "$t"' EXIT
git ls-files -z -- '*.go' >"$t/files" || { echo "gofmt-check: cannot list tracked files"; exit 2; }
# a tracked file deleted from the work tree (deletion not staged) would make gofmt fail vaguely
git ls-files --deleted -z -- '*.go' >"$t/gone" || { echo "gofmt-check: cannot list tracked files"; exit 2; }
if [ -s "$t/gone" ]; then
  tr '\0' '\n' <"$t/gone" | sed 's/^/gofmt-check: tracked file missing from the work tree: /'
  exit 2
fi
# the file list is empty when no Go file is tracked; xargs would then run gofmt on stdin
if [ -s "$t/files" ]; then
  xargs -0 gofmt -l <"$t/files" >"$t/out" 2>"$t/err" || { cat "$t/err"; echo "gofmt-check: gofmt failed"; exit 2; }
else
  : >"$t/out"
fi
if [ -s "$t/out" ]; then
  sed 's/^/gofmt: /' "$t/out"
  exit 1
fi
echo "gofmt-check: clean"
