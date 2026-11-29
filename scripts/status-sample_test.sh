#!/bin/sh
# status-sample_test.sh: self-check of examples/status-sample.sh with a fake bitc on PATH.
# No real bitc, no real state, no clock: XDG_STATE_HOME and SAMPLE_DATE are set per case.
set -eu
# run the whole case list once per shell (bash wraps big arithmetic, so it pins that case); each
# run makes its own temp state
if [ -z "${STS_SHELL:-}" ]; then
  for s in bash sh; do
    command -v "$s" >/dev/null 2>&1 || { echo "FAIL: $s is not on PATH"; exit 1; }
    STS_SHELL=$s sh "$0" || exit 1
  done
  exit 0
fi
shell=$STS_SHELL
sc=$(cd "$(dirname "$0")/.." && pwd)/examples/status-sample.sh
t=$(mktemp -d); trap 'rm -rf "$t"' EXIT
fail() { echo "FAIL: $*"; exit 1; }

# the fake bitc: a fixed multi-line report for `status --json`; exits 1 when FAKE_FAIL is set
mkdir "$t/bin"
cat >"$t/bin/bitc" <<'FAKE'
#!/bin/sh
[ "$1 $2" = "status --json" ] || exit 64
[ -z "${FAKE_FAIL:-}" ] || exit 1
[ -z "${FAKE_EMPTY:-}" ] || exit 0
cat <<'JSON'
{"a":1,
"b":[2,3]}
JSON
FAKE
chmod 755 "$t/bin/bitc"
PATH=$t/bin:$PATH; export PATH
XDG_STATE_HOME=$t/state; export XDG_STATE_HOME
unset SAMPLE_KEEP SAMPLE_DATE FAKE_FAIL FAKE_EMPTY
# the script's temp files go here, so a leftover can be seen at the end
mkdir "$t/tmp"; TMPDIR=$t/tmp; export TMPDIR
d=$t/state/bitc/samples
printf '%s\n' '{"a":1,"b":[2,3]}' >"$t/want"

# run DATE: one sample for DATE with the default keep; rc in $rc
run() { rc=0; SAMPLE_DATE=$1 "$shell" "$sc" >"$t/out" 2>&1 || rc=$?; }
# runk DATE KEEP: the same with SAMPLE_KEEP set (possibly empty)
runk() { rc=0; SAMPLE_DATE=$1 SAMPLE_KEEP=$2 "$shell" "$sc" >"$t/out" 2>&1 || rc=$?; }
count() { n=0; for f in "$d"/*; do [ -e "$f" ] || [ -L "$f" ] && n=$((n + 1)); done; echo "$n"; }

# S1: one run appends exactly one compact line, newline-terminated
run 2001-01-01
[ "$rc" = 0 ] || { cat "$t/out"; fail "S1: exit $rc, want 0"; }
cmp -s "$t/want" "$d/status-2001-01-01.jsonl" || fail "S1: sample is not the compact fake JSON plus newline"

# S2: a second run on the same date appends a second line to the same file
run 2001-01-01
[ "$rc" = 0 ] || fail "S2: exit $rc, want 0"
cat "$t/want" "$t/want" >"$t/want2"
cmp -s "$t/want2" "$d/status-2001-01-01.jsonl" || fail "S2: want two lines in one file"
[ "$(count)" = 1 ] || fail "S2: want one file, got $(count)"

# S5: private modes (checked while only this directory exists)
m=$(ls -ld "$d" | cut -c1-10)
[ "$m" = "drwx------" ] || fail "S5: samples dir mode $m, want drwx------"
m=$(ls -l "$d/status-2001-01-01.jsonl" | cut -c1-10)
[ "$m" = "-rw-------" ] || fail "S5: sample file mode $m, want -rw-------"

# S4 setup: foreign files that must survive every rotation below
printf 'keep\n' >"$d/notes.txt"; printf 'keep\n' >"$d/status-latest.jsonl"

# S3: 16 consecutive dates with SAMPLE_KEEP=14 leave the 14 newest daily files
i=2
while [ "$i" -le 16 ]; do
  runk "$(printf '2001-01-%02d' "$i")" 14
  [ "$rc" = 0 ] || fail "S3: day $i exit $rc"
  i=$((i + 1))
done
n=0; for f in "$d"/status-2001-*.jsonl; do n=$((n + 1)); done
[ "$n" = 14 ] || fail "S3: $n daily files, want 14"
[ ! -e "$d/status-2001-01-01.jsonl" ] && [ ! -e "$d/status-2001-01-02.jsonl" ] || fail "S3: the two oldest remain"
[ -f "$d/status-2001-01-03.jsonl" ] && [ -f "$d/status-2001-01-16.jsonl" ] || fail "S3: a newest file is gone"

# S4: foreign files are untouched
[ "$(cat "$d/notes.txt")" = keep ] && [ "$(cat "$d/status-latest.jsonl")" = keep ] || fail "S4: a foreign file was deleted or changed"

# S6: a failing bitc exits non-zero and creates no file for the day
rc=0; FAKE_FAIL=1 SAMPLE_DATE=2001-02-01 "$shell" "$sc" >"$t/out" 2>&1 || rc=$?
[ "$rc" = 1 ] || fail "S6: exit $rc, want 1"
[ ! -e "$d/status-2001-02-01.jsonl" ] || fail "S6: the failing run created the day's file"
# and an existing day's file is not changed
cp "$d/status-2001-01-16.jsonl" "$t/before"
rc=0; FAKE_FAIL=1 SAMPLE_DATE=2001-01-16 "$shell" "$sc" >"$t/out" 2>&1 || rc=$?
[ "$rc" = 1 ] || fail "S6: exit $rc on an existing day, want 1"
cmp -s "$t/before" "$d/status-2001-01-16.jsonl" || fail "S6: the failing run changed the day's file"

# S7: a bad SAMPLE_KEEP is a usage error and deletes nothing
for bad in 0 -3 abc '' 010 08 99999999999999999999 10000; do
  runk 2001-03-01 "$bad"
  [ "$rc" = 2 ] || fail "S7: SAMPLE_KEEP='$bad' exit $rc, want 2"
  [ "$(wc -l <"$t/out" | tr -d ' ')" -le 1 ] || fail "S7: SAMPLE_KEEP='$bad' message is not one line"
  n=0; for f in "$d"/status-2001-*.jsonl; do n=$((n + 1)); done
  [ "$n" = 14 ] || fail "S7: SAMPLE_KEEP='$bad' left $n daily files, want 14"
  [ ! -e "$d/status-2001-03-01.jsonl" ] || fail "S7: SAMPLE_KEEP='$bad' still ran bitc"
done
# the top of the range, 9999, is accepted and deletes nothing
runk 2001-03-01 9999
[ "$rc" = 0 ] || { cat "$t/out"; fail "S7: SAMPLE_KEEP=9999 exit $rc, want 0"; }
n=0; for f in "$d"/status-2001-*.jsonl; do n=$((n + 1)); done
[ "$n" = 15 ] || fail "S7: SAMPLE_KEEP=9999 left $n daily files, want 15"
# a bad SAMPLE_DATE is a usage error too
rc=0; SAMPLE_DATE=2001-1-1 "$shell" "$sc" >"$t/out" 2>&1 || rc=$?
[ "$rc" = 2 ] || fail "bad SAMPLE_DATE: exit $rc, want 2"

# S8: a symlink named like an old sample is never followed, deleted or counted
rm -rf "$t/state"
mkdir "$t/outside"; printf 'precious\n' >"$t/outside/target"
mkdir -p "$d"
ln -s "$t/outside/target" "$d/status-2000-01-01.jsonl"
printf 'x\n' >"$d/status-2000-01-02.jsonl"; printf 'x\n' >"$d/status-2000-01-03.jsonl"
runk 2000-01-04 2
[ "$rc" = 0 ] || { cat "$t/out"; fail "S8: exit $rc, want 0"; }
[ -L "$d/status-2000-01-01.jsonl" ] || fail "S8: the symlink was deleted"
[ "$(cat "$t/outside/target")" = precious ] || fail "S8: the symlink target changed"
[ ! -e "$d/status-2000-01-02.jsonl" ] || fail "S8: the regular old file was not rotated (the link was counted)"
[ -f "$d/status-2000-01-03.jsonl" ] && [ -f "$d/status-2000-01-04.jsonl" ] || fail "S8: a newest file is gone"
# a symlink at today's path: exit 2, target unchanged
ln -s "$t/outside/target" "$d/status-2000-02-01.jsonl"
run 2000-02-01
[ "$rc" = 2 ] || fail "S8: symlink at today's path exit $rc, want 2"
[ "$(cat "$t/outside/target")" = precious ] || fail "S8: a run wrote through the symlink"

# S9: the samples path is a regular file: exit 2 with a message, file untouched
rm -rf "$t/state"; mkdir -p "$t/state/bitc"
printf 'plain\n' >"$t/state/bitc/samples"
run 2000-03-01
[ "$rc" = 2 ] || { cat "$t/out"; fail "S9: samples path a regular file exit $rc, want 2"; }
[ -s "$t/out" ] || fail "S9: no message"
[ "$(cat "$t/state/bitc/samples")" = plain ] || fail "S9: the file at the samples path changed"

# S10: the samples directory is a symlink: exit 2, its target untouched
rm -rf "$t/state" "$t/linktarget"; mkdir -p "$t/state/bitc" "$t/linktarget"
ln -s "$t/linktarget" "$t/state/bitc/samples"
run 2000-03-01
[ "$rc" = 2 ] || fail "S10: symlinked samples dir exit $rc, want 2"
n=0; for f in "$t/linktarget"/* "$t/linktarget"/.[!.]*; do [ -e "$f" ] || [ -L "$f" ] && n=$((n + 1)); done
[ "$n" = 0 ] || fail "S10: the symlink target was written to"

# S11: a bitc that exits 0 but prints nothing: exit 1, no file written
rm -rf "$t/state"
rc=0; FAKE_EMPTY=1 SAMPLE_DATE=2000-04-01 "$shell" "$sc" >"$t/out" 2>&1 || rc=$?
[ "$rc" = 1 ] || fail "S11: exit $rc, want 1"
[ ! -e "$d/status-2000-04-01.jsonl" ] || fail "S11: an empty report created the day's file"

# S12: no temp file is left behind by any case above
n=0; for f in "$t/tmp"/status-sample.*; do [ -e "$f" ] && n=$((n + 1)); done
[ "$n" = 0 ] || fail "S12: $n temp files left in TMPDIR"
echo "status-sample_test: ok ($shell)"
