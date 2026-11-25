# Configuration

There are two files, and both must start with `version = 1`, use strict decoding (an unknown key
is an error) and not be group- or world-writable.

## The host file

The **host file** (`~/.config/bitc/bitc.toml`, or `--config`, or `BITC_CONFIG`) belongs to the
account. It sets capacities, memory floors, groups, priorities, providers, credentials, spend caps
and per-repo grants. A file named by `--config` or `BITC_CONFIG` must exist, or every command
exits 78; a missing default file just means built-in defaults:

```toml
version = 1

[host]
memory_floor = "6GiB"          # a pool that sets memory holds a job back below this much free memory
# io_pressure_max = 20           # percent (0 to 100) of PSI io full avg60; above it runs wait. Unset or 0: off. Linux only

[pools.lint]
slots = 1

[pools.heavy]
slots = 1
wait = "1h"
memory = "8GiB"                # an admission reservation, not a limit on the command
timeout = "2h"                 # ends a local run after 2h (exit 124); unset: no limit
# io_pressure_max = 10           # this pool's own max; overrides [host]; 0 turns it off here
```

`io_pressure_max` is a float from 0 to 100, in percent of the PSI `full avg60` figure of
`/proc/pressure/io`, which is the whole host's, also inside a container (the per-cgroup
`io.pressure` is not read); a value outside that range is a config error (78), as it is on macOS,
and a value of the wrong type (a string) is refused with the TOML decoder's message, which names
the line and column, as for other typed keys. A pressure above the max holds a run back (`STARVED <pool> (io pressure: ...)`, exit 75 when
its wait ends); a pressure at the max admits. See [`concepts.md`](concepts.md).

`timeout` is a duration (`30s`, `2h`, `1h30m`; not `0s`). It ends a **local** run that is still
going that long after its command started, with the same SIGTERM, grace and SIGKILL as a signal, and
exits **124** after printing `bitc: <pool>: time limit <dur> reached; terminated`. `bitc run
--timeout DUR` can only shorten it (or set one where the pool has none); a longer value is accepted
and ignored. On a terminal only the command's leader process is signalled, so children it started
can keep running after the limit. A remote run has its own `remote_limits.timeout`, and `--timeout`
does not apply to it.

A pool can share a group of units with other pools (`groups = { cpu = 3 }`), and a run can ask
for a different count with `bitc run --units cpu=2`. `groups_max = { cpu = 6 }` in the pool caps
what `--units` may ask for. See [`local-heavy-pool.md`](local-heavy-pool.md).

## The repo file

The **repo file** (`.bitc.toml` at the top of a work tree) belongs to the project. It can add
environment, hooks and refuse rules, and can only narrow what the host allows:

```toml
version = 1

[pools.heavy]
wait = "45m"                   # narrow only
env = { NODE_OPTIONS = "--max-old-space-size=8192" }

[pools.lint]
refuse = [{ tool = "tsc", reason = "typecheck runs in heavy" }]
```

A repo file cannot raise a capacity, lengthen a wait, enable a provider or remove a host refusal.
A host-only key in a repo file is an error (exit 78).

## Checking and reference

`bitc config check` validates both (`--repo PATH` checks a repo file other than the one in the
current work tree). Every key, its class (host, repo, narrow) and its default is in
[config-reference.md](config-reference.md); worked examples are in
[examples/config/](../examples/config/), [examples/node-monorepo/](../examples/node-monorepo/) and
[examples/python-monorepo/](../examples/python-monorepo/). Concepts (pools, groups, tickets, nested
holds, providers) are in [concepts.md](concepts.md).

A wrapper that needs to know whether bitc is usable should run `bitc config check`, not
`bitc version` (which reads no config). Exit 0 means a usable config; 78 means config errors.
From 0.1.2 on it also checks the state directory's permissions. It also refuses (78) an existing
state or accounting directory on a network filesystem.
