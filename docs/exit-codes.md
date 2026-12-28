# Exit codes and output

bitc returns the command's own exit code when the command ran. Otherwise it uses these codes,
never Go's default 2. stdout belongs to the command: bitc writes only the stderr lines below.

| Code | Name | Meaning | What the caller should do |
| --- | --- | --- | --- |
| the command's own | | the command ran, locally or remotely; `128+N` if a signal N killed it | treat it as the real result |
| 64 | usage | bad arguments or a malformed `BITC_*` value; unknown pool; refused by a refuse rule or hook; `--provider` not allowed; `--local` or `BITC_PROVIDER=local` on a pool with no local provider; a bad `--units` (malformed, above the group's units or `groups_max`, or a group the pool does not list); an uncreatable detached log | fix the call |
| 66 | no input | `wait`, `logs` or `cancel`: no such job | check the job name |
| 69 | unavailable | not Linux or macOS; a Linux-only feature in the macOS build (`bitc: <feature> runs on Linux only (this is a darwin build)`); a hook could not start, timed out or printed unparsable output; a container pool's runtime CLI is not on `PATH`, or docker failed before the container existed, or `bitc sweep` aborted its container sweep ([containers.md](containers.md)); no provider is usable; a remote job's own setup step failed; a remote job's command passed but its resource is not confirmed deleted (do not run it again, run `bitc sweep`); an internal error (a bitc bug) | do not retry blindly: stop and report |
| 75 | temporary failure | starved; a hook asked to wait; a remote infrastructure failure after the job started | wait, then run again |
| 78 | config | invalid config file (a `groups_max` that names a group the pool does not list, or is not 1 to the group's units, included); a host-only key in a repo file; a pool's `memory` or a `[providers.*]` table in the macOS build; `min_version` not met; an insecure, network-filesystem (NFS; on Linux also CIFS, SMB2, SMB, 9p, AFS and any FUSE mount) or newer-schema state dir, or an accounting dir on a network filesystem (`bitc sweep` there: after tearing down what is provably expired) | fix the configuration |
| 124 | still running; time limit | `wait`: the job has not ended. A local run: bitc ended it at its time limit (`pools.<p>.timeout`, `run --timeout`) | `wait`: call it again. A run: raise the limit or fix the command |

An internal error or panic prints `bitc: internal error: <msg>`, releases everything and exits 69.
It is never 75, so a bug that fails every time cannot keep a retrying caller looping.

## stderr lines

| Line | When |
| --- | --- |
| `STARVED <pool> (slots busy; waited <wait>)` | 75 from admission: every slot is busy and nobody is ahead; `<wait>` is the pool's wait as configured (after `--wait`), such as `3h` or `1h30m`; unscaled under `[test] time_scale` |
| `STARVED <pool> (<reason>)` | 75 from admission otherwise. Reasons: `queue; waited <wait>`, `group <g> busy: wanted <k> of <N> units; waited <wait>` (`k` the units this run asked for, with `--units` applied; `N` the group's size), `memory: <n> MiB available, floor <f> MiB`, `io pressure: <v>% full avg60, max <m>%`, `priority lane`, `nested child busy`, `pre_run: <why>`, `env hook: <why>` |
| `STARVED <pool> (<provider>: <why>)` | 75 from a remote job after it started, for example `pod <id> timed out after 61 min` |
| `bitc: <provider>: running <pool> locally: <why>` | a remote provider could not take the job and `local` is next |
| `bitc: <provider>: <pool>: trying <next>: <why>` | the same, when the next provider is remote |
| `bitc: <provider>: <pool>: not eligible for remote: <why>` | the job cannot go to that provider and no local fallback follows; 69 at the last provider |
| `bitc: <provider>: <pool> job <job> on <resource> (<size>) at <sha12>` | a remote job was launched |
| `pod: <line>` | output of the remote setup steps |
| `bitc: <provider>: <id>: not deleted: <why>; trying again in <wait>` | the delete after a remote job was refused or not confirmed; bitc tries six times |
| ``bitc: <provider>: <id> (<name>) is NOT confirmed deleted and may go on costing money until it is deleted, even after its expiry, <expiry>; delete it with `bitc sweep` `` | the last try failed too; printed under `BITC_LOG=quiet` too. A command that passed ends 69, any other exit code stays |
| `bitc: <pool>: refused: <reason>` | 64 from a refuse rule or hook |
| `bitc: <pool>: time limit <dur> reached; terminated` | 124 from a local run that reached its time limit; the command was sent SIGTERM, then SIGKILL after `grace` |
| `bitc: <pool>: container runtime "docker" not found on PATH ...` | 69 before admission: a pool with `container` and no docker CLI |
| `bitc: <pool>: docker could not start the container (it exited 125 before the command ran; its message is above)` | 69: docker failed before the container existed |
| `bitc: removed orphaned container <name> (its run is gone)` | a container pool's admission removed an orphan ([containers.md](containers.md)) |
| `bitc: <message>` | every other note, warning or error |

## `wait` outcomes

`bitc wait <job> [--timeout 9m] [--exit zero|job]` polls until the job ends or the timeout passes.

| Outcome | First stdout line | Exit (default `--exit zero`) | Exit with `--exit job` |
| --- | --- | --- | --- |
| the command ran, or the supervisor refused (64) or found a hook unusable (69) | `RESULT exit <code>` then the last 60 lines of the log | 0 | the job's code |
| starved or lost (75) | `RESULT starved` and the tail | 75 | 75 |
| internal error | `RESULT internal error` and the tail | 69 | 69 |
| still running | `RUNNING (no exit line yet after <s>s); last lines:` and 5 lines | 124 | 124 |
| unknown job or no log | `NO LOG <path> ...` | 66 | 66 |

A command that itself exits 75 shows `RESULT exit 75`: read the first line, not only the code.

## `result.json`

Every detached job writes `result.json` in its record; a foreground run writes one with
`--result PATH`. Fields: `origin` (`bitc` or `command`), `outcome` (`ok`, `command-failed`,
`timed-out`, `starved`, `refused`, `config`, `unavailable`, `interrupted`, `lost`, `internal`), `exit_code`,
`reason`, `pool`, `slot`, `provider`, `job`, `generation`, `hold_started`, `wait_ms`, `run_ms`.
`bitc status --json` follows [`status.schema.json`](status.schema.json).

A state dir on a network filesystem or FUSE gets the hint `set BITC_DIR (or --state-dir) to a local path (in a container, a tmpfs or a named volume)` after the refusal; the accounting dir, which `BITC_DIR` does not move, gets none.
