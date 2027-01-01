#!/bin/sh
# install-lines_test.sh: self-check of install-lines.sh in a throwaway git repo.
set -eu
il=$(cd "$(dirname "$0")" && pwd)/install-lines.sh
t=$(mktemp -d); trap 'rm -rf "$t"' EXIT
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE
export GIT_CEILING_DIRECTORIES=$t
r=$t/r
fail() { echo "FAIL: $*"; [ ! -f "$t/out" ] || cat "$t/out"; exit 1; }
# want CODE [VERSION]: install-lines.sh VERSION (default v1.2.3) on the repo exits CODE
want() {
  code=$1; rc=0
  sh "$il" "${2-v1.2.3}" "$r" >"$t/out" 2>&1 || rc=$?
  [ "$rc" = "$code" ] || fail "install-lines.sh ${2-v1.2.3}: exit $rc, want $code"
}
# has LINE: the output has exactly this line; lines N: it has N lines
has() { grep -qxF -- "$1" "$t/out" || fail "output lacks: $1"; }
lines() { [ "$(wc -l <"$t/out" | tr -d ' ')" = "$1" ] || fail "output is not $1 line(s)"; }
B=github.com/Exploded-views/bitc
# reset: both pages current, nothing else in docs/
reset() {
  rm -rf "$r"; mkdir -p "$r/docs/design"; git -C "$r" init -q -b main
  printf 'go install %s/cmd/bitc@v1.2.3\n' "$B" >"$r/README.md"
  printf 'Now [v1.2.3](https://%s/releases/tag/v1.2.3).\n' "$B" >"$r/docs/install.md"
  track
}
track() { git -C "$r" add -A; }
# page LINE...: docs/design/page.md holds these lines
page() { printf '%s\n' "$@" >"$r/docs/design/page.md"; track; }

# I1: clean is one line and 0
reset
want 0; lines 1; has 'install-lines: clean, 2 install lines name v1.2.3'

# I2: every wrong line is named, in both pages and below docs/, not only the first
printf 'x\ngo install %s/cmd/bitc@v1.2.0\n' "$B" >"$r/README.md"
printf 'curl -LO https://%s/releases/download/v1.2.1/checksums.txt\n\ntar -xzf bitc_1.2.1_linux_amd64.tar.gz\n' "$B" >"$r/docs/install.md"
page 'see `bitc_1.1.0_<os>_<arch>`'
want 1; lines 4
has 'README.md:2: found 1.2.0, want 1.2.3 (go install)'
has 'docs/install.md:1: found 1.2.1, want 1.2.3 (release URL)'
has 'docs/install.md:3: found 1.2.1, want 1.2.3 (asset name)'
has 'docs/design/page.md:1: found 1.1.0, want 1.2.3 (asset name)'

# I3: each kind is judged alone, inside and outside a code block
bad() { reset; page "$1"; want 1; lines 1; has "docs/design/page.md:1: found $2, want 1.2.3 ($3)"; }
bad "go install $B/cmd/bitc@v1.2.2" 1.2.2 'go install'
bad "https://$B/releases/download/v1.2.2/checksums.txt" 1.2.2 'release URL'
bad "https://$B/releases/tag/v1.2.2" 1.2.2 'release URL'
bad "Get [v1.2.2](https://$B/releases/tag/v1.2.3)." 1.2.2 'release URL'
bad 'the file bitc_1.2.2_darwin_arm64' 1.2.2 'asset name'
bad '{"release":true,"version":"1.2.2"}' 1.2.2 'version --json'
bad '{"version": "1.2.2"}' 1.2.2 'version --json'
bad "Run go install $B/cmd/bitc@v1.2.2." 1.2.2 'go install'
reset; page '```sh' "go install $B/cmd/bitc@v1.2.2" '```'
want 1; has 'docs/design/page.md:2: found 1.2.2, want 1.2.3 (go install)'

# I4: a current version does not hide a stale one on the same line
bad "https://$B/releases/download/v1.2.3/bitc_1.2.2_linux_amd64" 1.2.2 'asset name'
bad "https://$B/releases/download/v1.2.2/bitc_1.2.3_linux_amd64" 1.2.2 'release URL'
bad 'bitc_1.2.3_linux_amd64 bitc_1.2.2_linux_amd64' 1.2.2 'asset name'
bad "https://$B/releases/tag/v1.2.3 https://$B/releases/tag/v1.2.2" 1.2.2 'release URL'
bad "go install $B/cmd/bitc@v<x.y.z> or $B/cmd/bitc@v1.2.2" 1.2.2 'go install'
# a tag right behind a version does not make it a placeholder
bad "<code>go install $B/cmd/bitc@v1.2.2</code>" 1.2.2 'go install'
bad "| https://$B/releases/tag/v1.2.2<br> |" 1.2.2 'release URL'
bad "<p>Run go install $B/cmd/bitc@v1.2.2.</p>" 1.2.2 'go install'
bad "<code>go install $B/cmd/bitc@main</code>" main 'go install'

# I5: a newer version, a trial version and a longer number are wrong too
bad "go install $B/cmd/bitc@v1.3.0" 1.3.0 'go install'
bad "go install $B/cmd/bitc@v1.2.3-rc.1" 1.2.3-rc.1 'go install'
bad 'bitc_1.2.3-rc.1_linux_amd64' 1.2.3-rc.1 'asset name'
bad "https://$B/releases/tag/v1.2.30" 1.2.30 'release URL'

# I6: @latest is let through and counts as an install line; any other name is wrong
reset; printf 'go install %s/cmd/bitc@latest\n' "$B" >"$r/README.md"; want 0
bad "go install $B/cmd/bitc@main" main 'go install'
# shellcheck disable=SC2016
bad "go install $B/cmd/bitc@"'$V' 'no version' 'go install'

# I7: history, placeholders, other projects and other keys are not judged
reset
page '0.1.5 loaded it without the flag; fixed in 0.1.6.' 'From 0.1.2 on, v0.1.7 too.' \
  "https://$B/releases/tag/v1.<n>.<n>" \
  "go install $B/cmd/bitc@v<x.y.z>" "go install $B/cmd/bitc@<tag>" \
  "https://$B/releases/download/v<version>/bitc_<version>_linux_<arch>" \
  "https://$B/releases/latest" 'https://github.com/Exploded-views/crewkit/releases/tag/v0.0.1' \
  'go install example.com/x/cmd/x@v0.0.1' '{"bitc_version": "1.4.0"}' '{"version":"<x.y.z>"}'
want 0; lines 1; has 'install-lines: clean, 2 install lines name v1.2.3'

# I8: only tracked files of README.md and docs/ are read
reset
printf 'bitc_0.0.1_linux_amd64\n' >"$r/CHANGELOG.md"; track
printf 'bitc_0.0.1_linux_amd64\n' >"$r/docs/untracked.md"
want 0

# I9: no install line in README.md, in docs/install.md, or anywhere, is an error that names the page
none() { has "install-lines: no install line found in $1: did its wording change? (see scripts/install-lines.sh)"; }
reset; echo 'Use bitc.' >"$r/README.md"; want 1; lines 1; none README.md
reset; echo 'Use bitc.' >"$r/docs/install.md"; want 1; lines 1; none docs/install.md
echo 'Use bitc.' >"$r/README.md"; want 1; lines 2; none README.md; none docs/install.md
reset; git -C "$r" rm -q --cached docs/install.md; want 1; none docs/install.md

# I10: a tracked page that cannot be read is an error, not clean
reset; page 'x'; rm "$r/docs/design/page.md"
want 1; has 'install-lines: cannot read the tracked file docs/design/page.md'

# I11: a bad argument is 2, even on a clean repo
reset
for v in '' 1.2.3 v1.2 v1.2.3.4 v1.2.3-rc.1 v1..3 v.1.2 v1.2. vx.y.z latest 'v1.2.3 ' 'v1.2.3
v1.2.3'; do
  want 2 "$v"
done
rc=0; sh "$il" >"$t/out" 2>&1 || rc=$?
[ "$rc" = 2 ] || fail "no argument: exit $rc, want 2"
echo "install-lines_test: ok"
