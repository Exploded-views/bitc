#!/bin/sh
# install-lines.sh VERSION [DIR]: every install line in the tracked README.md and docs/**/*.md of the
# repository at DIR (default: this one) must name VERSION, the newest release, given as vN.N.N. It
# uses no network: .github/workflows/install-lines.yml asks GitHub for the version.
#
# An install line, inside or outside a code block, has at least one of:
#   go install         github.com/Exploded-views/bitc/cmd/bitc@VERSION
#   release URL        github.com/Exploded-views/bitc/releases/download/VERSION or .../releases/tag/VERSION,
#                      and a version that is the text of a markdown link to such a URL
#   asset name         bitc_N.N.N_...
#   version --json     "version":"N.N.N"
# Other text is not judged, so prose may name old versions ("fixed in 0.1.6"). An older and a newer
# version are both wrong. @latest is let through: Go resolves it to the newest release, so it cannot
# go stale. @main, or any other name, is wrong: it installs code that was never released. A <...>
# placeholder (v<x.y.z>, bitc_<version>_) is not an install line.
#
# Prints each wrong line as `file:line: found X, want Y (kind)` and exits 1. README.md or
# docs/install.md without any install line is an error too (exit 1): a rewording must not switch the
# check off. Exits 0 with one line when clean, 2 on a bad argument.
set -eu

usage() { echo "install-lines: usage: install-lines.sh vN.N.N [DIR]" >&2; exit 2; }
[ $# -ge 1 ] && [ $# -le 2 ] || usage
case "$1" in v*) want=${1#v} ;; *) usage ;; esac
case "$want" in
*[!0-9.]* | .* | *. | *..* | *.*.*.*) usage ;;
*.*.*) ;;
*) usage ;;
esac
cd "${2:-$(dirname "$0")/..}" || exit 2

t=$(mktemp -d)
trap 'rm -rf "$t"' EXIT
git ls-files -- README.md 'docs/*.md' >"$t/files" || { echo "install-lines: not a readable git work tree"; exit 1; }
: >"$t/hits"

# One "file:line: ok" or "file:line: found X, want Y (kind)" per install line and version.
while IFS= read -r f; do
	[ -r "$f" ] || { echo "install-lines: cannot read the tracked file $f"; exit 1; }
	awk -v want="$want" -v file="$f" '
		# the leading run of version characters of s; "" when there is none
		function lead(s,   i) {
			for (i = 1; i <= length(s); i++)
				if (index("abcdefghijklmnopqrstuvwxyz0123456789.+-_", substr(s, i, 1)) == 0) break
			return substr(s, 1, i - 1)
		}
		function judge(got, kind) {
			sub(/\.+$/, "", got) # the full stop of a sentence
			if (kind == "go install" && got == "latest") got = want
			sub(/^v/, "", got)
			if (got == "") got = "no version"
			if ((got, NR) in seen) return
			seen[got, NR] = 1
			if (got == want) print file ":" NR ": ok"
			else print file ":" NR ": found " got ", want " want " (" kind ")"
		}
		# judges what follows each match of re in the line, up to its first other character; a < there
		# makes it a placeholder only when no whole version or name stands before it (v0.1.5</code>,
		# v0.1.5.</p>): at most v and two numbers, as in v1.2.<n>
		function after(re, kind,   s, v) {
			s = line
			while (match(s, re)) {
				s = substr(s, RSTART + RLENGTH)
				v = lead(s)
				if (substr(s, length(v) + 1, 1) == "<" && v ~ /^v?([0-9]+\.)?([0-9]+\.)?$/) continue
				judge(v, kind)
			}
		}
		{
			line = tolower($0)
			after("exploded-views/bitc/cmd/bitc@", "go install")
			after("exploded-views/bitc/releases/(download|tag)/", "release URL")

			s = line
			while (match(s, /\[v?[0-9]+\.[0-9]+\.[0-9][^]]*\]\([^)]*exploded-views\/bitc\/releases\/(download|tag)\//)) {
				judge(lead(substr(s, RSTART + 1)), "release URL")
				s = substr(s, RSTART + RLENGTH)
			}
			s = line
			while (match(s, /bitc_v?[0-9]+\.[0-9]+\.[0-9][^_ \t]*_/)) {
				judge(substr(s, RSTART + 5, RLENGTH - 6), "asset name")
				s = substr(s, RSTART + RLENGTH)
			}
			s = line
			while (match(s, /"version"[ \t]*:[ \t]*"[^"]*"/)) {
				v = substr(s, RSTART, RLENGTH - 1)
				sub(/^"version"[ \t]*:[ \t]*"/, "", v)
				if (v !~ /^v?</) judge(v, "version --json")
				s = substr(s, RSTART + RLENGTH)
			}
		}' "$f" >>"$t/hits" || { echo "install-lines: awk failed on $f"; exit 1; }
done <"$t/files"

rc=0
if grep -v ': ok$' "$t/hits"; then rc=1; fi
for f in README.md docs/install.md; do
	if ! grep -q "^$f:" "$t/hits"; then
		echo "install-lines: no install line found in $f: did its wording change? (see scripts/install-lines.sh)"
		rc=1
	fi
done
[ "$rc" = 0 ] || exit "$rc"
echo "install-lines: clean, $(cut -d: -f1,2 "$t/hits" | sort -u | wc -l | tr -d ' ') install lines name v$want"
