# Status timer runbook

The spec drops the old host sampler: `bitc status --json` run from a timer replaces it. This
runbook samples the report every 5 minutes into one file per day, so you can look back at how busy
the pools and slots were. The sample script is [examples/status-sample.sh](../examples/status-sample.sh).
It runs `bitc status --json` (the `bitc` on `PATH`), joins the report onto one line and appends it to
that day's file. It is a sibling of the [sweep timer](sweep-timer.md).

Copy the script somewhere stable (for example `~/.local/bin/status-sample.sh`) and make it
executable. A systemd **user** timer that runs it every 5 minutes needs these two unit files.

```ini
# ~/.config/systemd/user/bitc-status-sample.service
[Unit]
Description=Sample bitc status --json

[Service]
Type=oneshot
Environment=PATH=%h/go/bin:/usr/local/bin:/usr/bin:/bin
ExecStart=%h/.local/bin/status-sample.sh
```

```ini
# ~/.config/systemd/user/bitc-status-sample.timer
[Unit]
Description=Sample bitc status every 5 minutes

[Timer]
OnBootSec=2min
OnUnitActiveSec=5min

[Install]
WantedBy=timers.target
```

Then enable the timer:

```sh
systemctl --user daemon-reload && systemctl --user enable --now bitc-status-sample.timer
loginctl enable-linger $USER
```

`enable-linger` lets the timer run without a login session. Adjust `PATH` and `ExecStart` to
wherever `bitc` and the script are installed.

## Where the samples live

Samples are in `$XDG_STATE_HOME/bitc/samples/` (`~/.local/state/bitc/samples/` when
`XDG_STATE_HOME` is unset), one file per UTC day named `status-YYYY-MM-DD.jsonl` with one JSON
report per line. The script creates the directory with mode 0700 and the files 0600 (ones that
already exist keep their mode).

The script keeps the newest `SAMPLE_KEEP` daily files (default 14) and deletes older ones after each
sample, so the samples take a bounded amount of disk. Set `SAMPLE_KEEP` in the service with
`Environment=SAMPLE_KEEP=30`. It must be 1 to 9999 with no leading zero. The script only ever deletes regular
files named exactly `status-YYYY-MM-DD.jsonl` in that directory; anything else there, and any
symlink, is left alone.

It exits 1 when `bitc status --json` fails or prints nothing (and writes nothing), and 2 for a bad
`SAMPLE_KEEP` or `SAMPLE_DATE`, the day's path a symlink or not a regular file, or the samples path
a symlink or not a directory, so a broken run shows as a failed unit:

```sh
journalctl --user -u bitc-status-sample
systemctl --user list-timers bitc-status-sample.timer
```

## Reading one day's samples

With [jq](https://jqlang.github.io/jq/), each line is one report. For example, to list each
sample's time with the number of holders and waiters per pool, then print the whole report of the
last sample:

```sh
f=${XDG_STATE_HOME:-$HOME/.local/state}/bitc/samples/status-2026-01-15.jsonl
jq -c '{time, pools: [.pools[] | {name, held: (.holders | length), waiting: (.waiters | length)}]}' "$f"
tail -n 1 "$f" | jq .
```

The fields of a report are described in [status.schema.json](status.schema.json); pick the ones you
want to track with `jq '{...}'`.
