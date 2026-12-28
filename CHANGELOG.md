# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project
adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.1.9] - 2026-12-28

### Added

- `end` lines in `history.jsonl` now carry `peak_rss_kb`, the job command's peak memory in KiB, to
  help pick pod sizes and local reservations. It is the largest single process that was waited for,
  not the sum of the job's processes, and on Linux it is never below the peak bitc had itself reached
  when it started the command. A job ended by a signal (its time limit, a cancel, the OOM killer) may
  read too low. The field is left out for container pools, for commands that could not start, on an
  `ssh` host when the job was killed at its time limit or ended 127 or 69, and whenever the figure is
  unknown
  ([#139](https://github.com/Exploded-views/bitc/issues/139)).

### Changed

- `--local` and `BITC_PROVIDER=local` need a pool whose providers include `local`; on any other pool
  bitc exits 64 and says what to do instead: leave the flag or the variable out, or use a pool that
  lists `local`. `bitc config hook-env` does the same while the variable is set.

### Fixed

- The delete of a remote resource after its job is now checked. A refused delete is tried again after 2,
  5, 10, 20 and 30 s (after a RunPod 429 as long as its `Retry-After` says when that is longer, at most
  90 s), each wait with a random part of up to half of it added, and an accepted one is confirmed against
  the provider's list (not on `ssh`, whose slots stay). When the resource is still not confirmed gone,
  bitc says on stderr, under `BITC_LOG=quiet` too, that it may go on costing money until it is
  deleted, and keeps its reservation so that `bitc sweep` or the next launch deletes it at once. A
  command that passed then ends 69 instead of 0.
  The ledger's `end` line is written when the resource is confirmed gone or its expiry passes. The
  sweep's line for such a resource now reads `orphaned: its delete was not confirmed`.
- The agent's removal of `~/.ssh` after a code fetch now follows symlinks before it decides: a
  worker home that leads out of the worker's own sandbox through a symlink keeps its `.ssh`. On an
  ssh host only root could set up such a home
  ([#126](https://github.com/Exploded-views/bitc/issues/126)).
- With `transport = { kind = "upload" }` on RunPod, one 404 answer to the code upload no longer ends the
  job with exit 75 before its command runs. Right after the start bitc takes a 404 to mean that the proxy
  does not know the pod yet, says so once, and sends again until the start timeout or 10 minutes after the
  first try. It does the same for 429 and 520 to 524. A 404 that never ends now takes that long to fail; network
  errors and 502 to 504, tried again until the start timeout before, now have the same 10 minute limit.
- bitc reads a pod's log and status between two tries of the upload, so a pod that is gone or a failed
  setup is reported as that at the next read (status: every 60 s). When the upload's limit comes before that
  read, it is still reported as a failed upload. While one try waits for its answer nothing is read, at most
  until that limit.
- Processes that end on a pod after their parent is gone no longer stay in the process table until the pod
  is deleted. A test that waits for such a process to disappear works there now as on any other machine.
- A watched RunPod job asks RunPod's API far less often, so that several jobs stay within the account's
  quota: the log is read every 10 s before the command starts and every 30 s after it, and the status every
  60 s, while the pod's own results server says every 5 s when the command started and ended. The new
  `log_interval` (the reads after the start, and before it when shorter than 10 s) and `status_interval`
  in `[providers.runpod]` set them, each 5 s to 5 min.
- A pod now runs its job under a user and group number drawn for that pod, from 20000 to 59999, where
  every pod used 10001 before. The kernel counts some limits, inotify instances for one, for a user number
  over all containers of a machine, so jobs could fail with "too many open files" because of other pods
  there. An image that holds files for owner 10001 must no longer count on the job owning them. An image
  that already has a `bitcjob` line in `/etc/passwd` keeps the number in it when user and group number are
  the same and are 10001 or from 20000 to 59999; any other such line now fails the setup (`job-user`, exit
  75). Before, the line was ignored. When no number can be drawn or written down, the job runs as 10001 as
  before and the pod's log says so.

### Known issues

- The new tries of a refused delete, and exit 69 for a resource that is left behind, have been tested
  against stand-ins for the provider only. In the trial on real RunPod pods no delete was refused.
- A pod whose delete was refused to the end: when bitc cannot store that (a full disk, or its launch lock
  held by another bitc for more than 30 s), `bitc sweep` deletes the pod only after its expiry, although
  bitc's message says otherwise. When bitc is killed during the new tries, nothing is stored either, and
  the cost of that pod is missing from the ledger.
- An answer of the RunPod API that is no list of pods, but has status 200, is read as an empty list, so a
  pod can be taken for deleted.
- When the clock is set back before `bitc sweep` deletes a pod that was left behind, the ledger can show a
  negative cost for it.
- macOS builds still refuse the built-in remote providers (`ssh`, `runpod` and `sprites`, exit
  78); only exec plugins run there (behind `[host] experimental_remote = true` since 0.1.6).
  macOS as a client to the built-in remote providers
  ([#4](https://github.com/Exploded-views/bitc/issues/4)) is planned for a later release.
- On macOS, bitc never removes the private plugin copies under `<state>/plugins/<type>/bin/`, so
  a copy of each plugin version bitc has run stays there until you delete it. A bitc that is
  already running when its binary is replaced in place starts the new binary as its plugin shim;
  restart long-running bitc processes after an upgrade.
- Sprites jobs stay refused (exit 78) in this release; enabling them is tracked in
  [#6](https://github.com/Exploded-views/bitc/issues/6).

## [0.1.8] - 2026-12-21

### Added

- The `upload` code transport now works on RunPod. With `transport = { kind = "upload" }` in
  `[providers.runpod]`, bitc bundles exactly the job's commit (bounded by `max_bundle`) and sends it
  to the pod over its results server once the agent has started: no ref is pushed, and no deploy key
  or other forge credential reaches the pod. A bundle that cannot be built creates no pod; one that
  is not accepted in time fails the job with exit 75 and no fallback. `upload` is refused (exit 78)
  together with an agent the pod builds from a commit and image; `agent.module_dir` builds work.
- RunPod cost centre. `cost_center = "<id>"` in `[providers.runpod]` (host file only) attributes
  every pod bitc creates to that RunPod cost centre: right after the create, bitc attaches the pod
  and reads the centre back. A pod that cannot be attributed is deleted and the call ends 75
  (STARVED) with no retry and no fallback. A refused attach (401, 403, 404 or 409) pauses the
  provider like other unavailable errors; any other attach failure does not count toward the
  breaker, which counts failures after the job began. The error says whether the pod was
  confirmed gone. If the delete fails, or bitc is killed between the create and
  the attach, the pod stays unattributed until core's teardown, the agent's self-delete or
  `bitc sweep` removes it. With no `cost_center` nothing changes.

### Changed

- The deploy-key fetch on the git-push transport, including the `agent = { source = "build" }`
  stub's fetch, now ignores ssh config files (the agent user's `~/.ssh/config` and
  `/etc/ssh/ssh_config`). An ssh-provider host or a custom pod image that reaches the git server
  only through a `ProxyCommand`, `ProxyJump`, `Port` or `Hostname` in ssh config must reach it
  directly. Host keys are still checked strictly, against bitc's built-in pinned list only, and
  the deploy key is the only identity offered. The system known-hosts file is no longer
  consulted, so a host that relied on it for a git server outside the built-in list can no
  longer fetch.
- A `sh -c` (or `env -S`) string whose here-document is left open at the end now parses, as in
  bash, so every command in it is checked against the classify rules. Before, such a string was
  unparsable: only its leading command was checked, with a debug note. The shell parser
  `mvdan.cc/sh/v3` is updated to 3.15.0.

### Fixed

- The agent no longer removes a real user's `~/.ssh`. Every release from 0.1.0 through 0.1.7 is
  affected in two ways: a job on an ssh-provider host whose code is cloned over ssh with a deploy
  key (the git-push transport) removed the host's `/root/.ssh`, and running the agent's Go tests on
  a Linux machine removed that user's `~/.ssh`. The removal now happens only inside a bitc worker's
  own sandbox (a pod's `/root`, an ssh slot's home). The upload transport was never affected.

### Security

- Builds and CI use Go 1.27.5, which fixes the standard-library `net/http` advisory
  GO-2026-7052 that `govulncheck` reports in Go 1.27.4. Releases 0.1.0 through 0.1.7 were built
  with an affected Go; the next release is built with 1.27.5.

### Known issues

- macOS builds still refuse the built-in remote providers (`ssh`, `runpod` and `sprites`, exit
  78); only exec plugins run there (behind `[host] experimental_remote = true` since 0.1.6).
  macOS as a client to the built-in remote providers
  ([#4](https://github.com/Exploded-views/bitc/issues/4)) is planned for a later release.
- On macOS, bitc never removes the private plugin copies under `<state>/plugins/<type>/bin/`, so
  a copy of each plugin version bitc has run stays there until you delete it. A bitc that is
  already running when its binary is replaced in place starts the new binary as its plugin shim;
  restart long-running bitc processes after an upgrade.
- Sprites jobs stay refused (exit 78) in this release; enabling them is tracked in
  [#6](https://github.com/Exploded-views/bitc/issues/6).

## [0.1.7] - 2026-12-02

### Added

- RunPod sizes can list fallback CPU types. A `[providers.runpod]` size may add
  `fallback = [{ cpu_type = "...", vcpu = N, usd_per_hour = X }, ...]` (one to four entries, each
  with its own vcpu and price). When the preferred type has no capacity, the create tries the
  fallbacks in order; any other error still ends the create. The cap check assumes the dearest
  type, the ledger books the price of the type that was created, and one stderr line names the
  size and the type ([#8](https://github.com/Exploded-views/bitc/issues/8)).
- RunPod data centres. `data_centers = ["US-TX-3", "US-KS-2"]` in `[providers.runpod]` is an
  ordered list of one to eight data centres. A create walks it type-major: each CPU type of the
  size in every data centre in order, one data centre per attempt, moving on only when there is
  no capacity. A pool can set its own list with `remote_limits.data_centers = { runpod = [...] }`,
  and `remote_limits.us_only = true` makes a config error (exit 78) of any data centre in effect
  for the pool whose ID does not start with `US-`; it is a check, never a filter (host file only).
  The stderr note names the data centre when a fallback was used
  ([#7](https://github.com/Exploded-views/bitc/issues/7)).
- IO pressure admission. `io_pressure_max`, set under `[host]` for every pool or in a pool (the
  pool's value wins; `0` turns it off for that pool), is a percentage from 0 to 100 of the PSI
  `full avg60` figure in `/proc/pressure/io`. A run that would be admitted waits in FIFO order
  while the pressure is above the max, and if its wait ends it exits 75 with `STARVED <pool> (io
  pressure: 35.50% full avg60, max 20%)`. Where the kernel has no PSI the check is skipped with a
  warning (and a `bitc doctor` warning), never an error. `bitc status` shows the pressure beside
  `MemAvailable`, and `bitc status --json` gains an optional `io_pressure` object. On macOS the key
  is a config error (exit 78), like a pool's `memory`. `bitc config explain` prints
  `host.io_pressure_max` (`unset` when it is not set)
  ([#10](https://github.com/Exploded-views/bitc/issues/10)).

### Changed

- The one-entry `data_center` key in `[providers.runpod]` is now checked like each `data_centers`
  entry (`[A-Z0-9][A-Z0-9-]{1,31}`); a value outside that shape is a config error (exit 78)
  instead of a create that RunPod refuses. This includes `data_center = ""`, which used to mean
  unset: remove the key instead ([#7](https://github.com/Exploded-views/bitc/issues/7)).

### Fixed

- The container orphan sweep could remove a live run's container. On Linux, bitc reads
  `/proc/locks` to see whether a run still holds its ticket, and the kernel hands that file out a
  page at a time, so while other locks come and go one read can miss a held lock. The sweep now
  removes a container (and a run's cidfile and env file) only while holding the ticket's lock
  itself, taken without waiting and kept through the removal. `bitc status`, `bitc sweep
  --dry-run` and the legacy-holder view, which only look, read the lock table again until two
  reads agree, so a held slot no longer shows as free on one bad read.

### Known issues

- macOS builds still refuse the built-in remote providers (`ssh`, `runpod` and `sprites`, exit
  78); only exec plugins run there (behind `[host] experimental_remote = true` since 0.1.6).
  macOS as a client to the built-in remote providers
  ([#4](https://github.com/Exploded-views/bitc/issues/4)) is planned for a later release.
- On macOS, bitc never removes the private plugin copies under `<state>/plugins/<type>/bin/`, so
  a copy of each plugin version bitc has run stays there until you delete it. A bitc that is
  already running when its binary is replaced in place starts the new binary as its plugin shim;
  restart long-running bitc processes after an upgrade.
- Sprites jobs stay refused (exit 78) in this release; enabling them is tracked in
  [#6](https://github.com/Exploded-views/bitc/issues/6).
- The agent can remove a real user's `~/.ssh` (every release since 0.1.0): on an ssh-provider
  host with the git-push transport it removes `/root/.ssh`, and the agent's Go tests on Linux
  remove the running user's `~/.ssh`. The upload transport is not affected. Fixed in
  [Unreleased].

## [0.1.6] - 2026-12-01

### Added

- Local pools can run their commands in a docker container (OrbStack on a Mac).
  `pools.<p>.container = { image, runtime = "docker", mounts, cpus, memory }` (host file only)
  keeps admission, slots, groups, FIFO and the time limit as they are, and runs the admitted
  command as `docker run` with the work tree mounted at the same path as the working directory;
  the exit status is the command's. Each container is named `bitc-<ticket id>` (unique per run,
  so runs that share a `--name` never remove each other's) and labelled `bitc.job`, `bitc.pool`,
  `bitc.state` and `bitc.ticket`, and bitc force-removes it at the time limit, on INT, TERM or
  HUP, on `bitc cancel`, and when bitc is SIGKILLed (a guard process on a lifeline pipe, on Linux
  and macOS). `bitc sweep` and the next admission remove orphaned containers by label, and a
  sweep error aborts the sweep: nothing more is deleted (containers removed earlier in it stay
  removed) and `bitc sweep` exits 69 after the rest of its work. Every removal is by full
  container id (from the cidfile or `docker ps --no-trunc`), never by name; docker runs with
  bitc's own environment, and an env value docker's env file cannot hold (line break, NUL,
  invalid UTF-8, 64 KiB or more) is 78 naming the key. The container gets a minimal environment,
  not the host's, in a 0600 `--env-file` that bitc removes when the run ends (its values never
  reach docker's command line). A missing docker CLI, or docker failing before the container
  exists, is exit 69; a bad `container` table is 78. See [docs/containers.md](docs/containers.md)
  ([#60](https://github.com/Exploded-views/bitc/issues/60)).
- `[providers.runpod] pod_env = { NAME = "value" }` adds host-set variables to the RunPod pod's
  environment at create. Host file only (a repository file that sets it is refused), at most 16
  entries; names match `^[A-Z][A-Z0-9_]{0,63}$` and may not be `PATH`, `HOME`, `SHELL`, `USER`,
  `PUBLIC_KEY`, `JUPYTER_PASSWORD`, `WGETRC`, `XDG_CONFIG_HOME`, `IFS`, `SYSTEM_WGETRC`,
  `OPENSSL_CONF`, `OPENSSL_MODULES`, `SSLKEYLOGFILE`, `GLIBC_TUNABLES`, `HOSTALIASES`,
  `RES_OPTIONS`, `TMPDIR`, `ENV`, `BASH_ENV`, `LOCALDOMAIN` or `PS4`, start with `BITC_`,
  `RUNPOD_`, `LD_`, `SSH_`, `SSL_`, `GIT_`, `GO`, `CGO_`, `CURL_` or `MALLOC_`, or end with
  `_PROXY`; values are at most 256 bytes, with no control character and no `{{`. A value under a
  name containing `TOKEN`, `KEY`, `SECRET`, `PASS`, `AUTH` or `CRED` joins the run's redaction
  list from 8 bytes; any other value joins only at 16 bytes or more and when it does not start
  with `/`. Shorter values stay out so flags and counts such as `TOKENIZERS_PARALLELISM=false`
  are not rewritten in every history line. The ownership tag and the other `BITC_` keys cannot be set, the job does not
  receive the entries, and `bitc config explain` shows the names with `<redacted>`
  ([#47](https://github.com/Exploded-views/bitc/issues/47)).
- `[compat.flock.<pool>]` lets bitc share a pool with shell callers built on ONE lock file (the
  `flock heavy.lock cmd`, gate and slot-file shape), so bitc, live shell holders and bare `flock`
  callers exclude each other in both directions. Keys `lock`, `gate`, a `slot` template with
  `{n}` and `exclusive` (default false; `true` for a bench pool that takes the gate and the lock
  exclusive). Status and doctor do not show shell holders of these pools; a busy legacy lock ends
  `STARVED <pool> (legacy pool: <path> busy)`. Time-boxed like `[compat]` (spec 12.2)
  ([#33](https://github.com/Exploded-views/bitc/issues/33)).
- A runbook and example script for sampling `bitc status --json` on a timer, with daily files and a retention bound ([#43](https://github.com/Exploded-views/bitc/issues/43)).
- A host key `priority.aging` (default `5m`; `0s` turns aging off). A normal caller that has waited this long queues with the high tickets by arrival time instead of behind all of them ([#56](https://github.com/Exploded-views/bitc/issues/56)).
- `bitc status --json` marks a normal waiter that has waited `priority.aging` with `"aged": true` (absent otherwise; `class` stays `normal`), and the text view shows its class as `normal (aged)` ([#106](https://github.com/Exploded-views/bitc/pull/106)).

### Changed

- `bitc status` lists a pool's waiters in the order admission will take them (effective class, then wait start), not in ticket-name order ([#106](https://github.com/Exploded-views/bitc/pull/106)).
- By default a normal caller no longer waits behind the high lane for more than 5m: once its ticket is that old it passes the priority lane and queues by arrival with the high tickets, and an aged caller also passes the legacy high marker of a `[compat]` pool. Set `priority.aging = "0s"` for the old behaviour ([#56](https://github.com/Exploded-views/bitc/issues/56)).

### Fixed

- The status JSON schema (`docs/status.schema.json`) now marks a waiter's `waited_s` as optional, since reports made before it existed lack it.
- A remote job could be reported lost before its command started when the host read the agent's identity file while it was being written; the file is now written atomically and a partly written one counts as not yet written.
- The Sprites probe kit no longer takes a delete that answers 404 as proof a Sprite is gone: it checks the listing after every delete the client answers as done (a 2xx or a 404), so a Sprite still running keeps counting toward the spend cap and the one-Sprite rule, and a Sprite that cannot be confirmed gone is a loud failure.
- The Sprites probe kit now reports a kit Sprite the listing shows with its whole name in another case as a leftover and never deletes it (the pre-run sweep stops the run), instead of missing it in its 404 check and its sweeps; its lists now read the whole org, so a Sprite of another organization anywhere in the listing makes them fail.
- The Sprites probe kit no longer takes a 404 on deleting an odd-named Sprite as proof it is gone when the listing shows the part after the kit prefix in another case, and never confirms such a 404 for a name outside ASCII.
- The Sprites probe kit's DeleteSprite needs a Sprite the run knows, a failed create of a re-used name keeps the earlier record, and ApplyBuildPolicies refuses a LimitMB outside 1..16384.
- A command run under a hold no longer outlives a supervisor killed before the hold recorded the command's process group: the command now starts only after it is recorded.
- The agent refuses a slot account uid or gid above 2147483647, since it uses them as int.
- The reference plugin's fake API refuses a job id that is not a plain id and serves only the result files it documents.
- The manual `privileged` workflow now tests the commit of the branch it is dispatched on, and no longer takes a ref to check out.
- The Sprites probe kit's typed calls now go through the run's Sprite book: a typed write, GetSprite or FSRead needs a live Sprite of the run, ListCheckpoints and GetCheckpoint need a Sprite the run created, Run and Exec refuse a MaxRunAfterDisconnect above 30 seconds, a restore after the kit deleted its Sprite is counted as a live Sprite again, and a raw table write's body may carry only the keys and values the probes use.
- The Sprites probe kit's fallback delete no longer takes a 404 as proof a Sprite is gone: after the 404 it lists the kit's Sprites and matches the name exactly, and a Sprite still listed (or a list that fails) is an error, so the one-live slot is not freed while the Sprite still runs.
- The Sprites probe kit's raw requests are now default-deny for writes: only a config or label update of a live Sprite of the run and its privileges and resources policies may be written, reads under a Sprite need a live Sprite of the run, and a refused request fails the probe that sent it instead of looking like an answer.
- The Sprites probe kit's fallback delete, used for a name the client refuses, now sends the name escaped once as a single path segment (including `;` and `,`) through its own request rather than the raw request. It used to escape it twice, so the server could answer 404 for a Sprite that was still live and the kit took it as deleted.
- The Sprites probe kit's raw request now sends a path only when each segment after `/v1/` is plain letters, digits, `.`, `_`, `~` or `-`; anything else, such as `%`, a control byte or an empty segment, is refused and nothing is sent.
- The Sprites probe kit's raw request refuses a path containing `;` and sends nothing, as it already does for `?` and `#`.
- The Sprites probe kit's one-live-Sprite guard now cleans a raw request's path and ignores its case before refusing a create, so a spelling such as `/v1//sprites`, `/v1/./sprites` or `/v1/Sprites` is refused too ([#74](https://github.com/Exploded-views/bitc/issues/74)).
- A remote tool URL with whitespace or a control character is now refused when the config is loaded (exit 78), as the agent URL is.
- An agent URL with whitespace or a control character is now refused when the config is loaded (exit 78). The download and install stubs also single-quote the expected sha256, as the build stub does.
- The download and install stubs pass the agent URL to curl and wget exactly as configured: it is single-quoted for sh, so a $ or a backtick in it is not expanded.
- The start stubs no longer pass the deploy key or the RunPod API key to the tools they run (the agent download, its checksum, and the build stub's checkout and build): both are unset before the stub's first command and given back only to the agent they exec ([#73](https://github.com/Exploded-views/bitc/issues/73)).
- The build agent's start stub no longer leaves the deploy key in the environment of the checkout and the build: it unsets BITC_DEPLOY_KEY before it writes the key file and gives the key back only to the agent it execs ([#73](https://github.com/Exploded-views/bitc/issues/73)).
- `status` on macOS says `memory: not used on macOS (no memory admission)` instead of `memory: unreadable (/proc/meminfo)`, and `status --json` gains `memory.applies` (false off Linux) ([#49](https://github.com/Exploded-views/bitc/issues/49)).
- `bitc status` text prints each holder on one line: control characters in its command (a newline in a `bash -c` script, a tab, CR, ESC) are escaped as `\n`, `\t`, `\r`, `\x1b`, and a very long command is shortened with ` [truncated]`; `--json` keeps the exact argv ([#50](https://github.com/Exploded-views/bitc/issues/50)).
- Every Sprites network policy bitc sets now ends in a catch-all deny rule
  (`{domain: "*", action: "deny"}`) after the allowed domains, so a domain not on the list is
  refused instead of allowed by the platform default; no domains means deny-all, and a `*` allow or
  deny supplied by a caller is refused. The policy is read back and must match exactly, rules and
  order, with no other field, or the job does not proceed and the Sprite can no longer be exec'd or
  attached; the probe kit's raw API call cannot change a network policy. Sprites jobs stay refused
  in this release: this only makes the policy itself correct
  ([#6](https://github.com/Exploded-views/bitc/issues/6)).
- The Sprites refusal message, `docs/providers.md` and the README no longer say the network policy
  leaves egress open (it now ends in a deny-all rule; Sprites jobs stay refused, and enabling them
  is still tracked in [#6](https://github.com/Exploded-views/bitc/issues/6)), and
  `docs/providers.md` lists every refused `pod_env` name.

### Security

- On macOS an exec plugin provider now needs `[host] experimental_remote = true`, as on Linux.
  In 0.1.5 a `[providers.<type>]` table with a `plugin` pin (a remote provider with spend
  accounting) loaded and ran on macOS without the flag, although remote providers are off by
  default everywhere. Without it the load is now refused with exit 78 and the usual message (plus
  the cleanup line for `sweep`, `doctor --remote` and a host with leftovers). The built-in `ssh`,
  `runpod` and `sprites` tables stay refused on macOS whatever the flag says.

### Known issues

- macOS builds still refuse the built-in remote providers (`ssh`, `runpod` and `sprites`, exit
  78); only exec plugins run there (behind `[host] experimental_remote = true` since 0.1.6).
  macOS as a client to the built-in remote providers
  ([#4](https://github.com/Exploded-views/bitc/issues/4)) is planned for a later release.
- On macOS, bitc never removes the private plugin copies under `<state>/plugins/<type>/bin/`, so
  a copy of each plugin version bitc has run stays there until you delete it. A bitc that is
  already running when its binary is replaced in place starts the new binary as its plugin shim;
  restart long-running bitc processes after an upgrade.
- Sprites jobs stay refused (exit 78) in this release; the egress policy is now correct, and
  enabling Sprites jobs is tracked in [#6](https://github.com/Exploded-views/bitc/issues/6).

## [0.1.5] - 2026-11-16

### Added

- Exec plugins run on macOS. `[providers.<type>]` with a `plugin` pin now loads on a macOS client
  (the built-in `ssh`, `runpod` and `sprites` stay refused there). bitc runs a private, 0500,
  content-addressed copy of the pinned plugin through a `__plugin-exec` shim that stays the
  plugin's parent, forwards `SIGTERM`, `SIGINT` and `SIGHUP`, and takes the plugin's process group
  down if bitc is killed. Thin and universal Mach-O plugins are accepted, and one that carries
  `com.apple.quarantine` is refused with the `xattr -d com.apple.quarantine` fix. **Known limit:**
  macOS has no `no_new_privs`, so a plugin's process cannot be stopped from gaining privileges
  through setuid or setgid programs as it is on Linux; only run plugins you trust as you would any
  program run as your user ([#26](https://github.com/Exploded-views/bitc/issues/26)).

### Changed

- `golang.org/x/sys` is updated from 0.49.0 to 0.50.0.

### Fixed

- On Linux without a readable `/proc/locks` (no procfs, an LSM or seccomp denial, or gVisor),
  `bitc status`, `bitc doctor` and `bitc sweep --dry-run` no longer take a brief try-lock to
  read pool slot holders, which could make a free slot look busy to a concurrent admission.
  They take no lock and show such a slot as `unknown`, with its units as on any holder line
  (`"unknown": true` in `status --json`, documented in `docs/status.schema.json`); `doctor`
  prints one `warn locks:` line naming `/proc/locks`, and `sweep --dry-run` never counts an
  unknown slot as reclaimable
  ([#24](https://github.com/Exploded-views/bitc/issues/24)).

### Security

- Builds and CI use Go 1.27.4, which fixes the standard-library `net/http` advisory
  GO-2026-6859 that `govulncheck` reports in Go 1.27.3.

### Known issues

- macOS builds still refuse the built-in remote providers (`ssh`, `runpod` and `sprites`, exit
  78); only exec plugins run there. macOS as a client to the built-in remote providers
  ([#4](https://github.com/Exploded-views/bitc/issues/4)) is now planned for 0.1.6.
- On macOS, bitc never removes the private plugin copies under `<state>/plugins/<type>/bin/`, so
  a copy of each plugin version bitc has run stays there until you delete it. A bitc that is
  already running when its binary is replaced in place starts the new binary as its plugin shim;
  restart long-running bitc processes after an upgrade.
- Sprites stays refused until the catch-all egress deny lands
  ([#6](https://github.com/Exploded-views/bitc/issues/6)).
- A run from a working directory in the high priority lane (`priority.high_cwd` or
  `priority.high_cwd_contains`) can still starve normal runs in the same pool while high runs keep
  overlapping; aging is now planned for 0.1.6.

## [0.1.4] - 2026-11-04

### Added

- `bitc status` shows how long runs have waited. A pool with waiters prints
  `lint: 1/1 slots held, 3 waiting (wait 3h, oldest 1h22m)`, the pool's configured wait and its
  longest waiter's age, and each waiter line ends `since <ts> (<age>)`. `status --json` adds per
  pool `wait` (the configured wait) and `oldest_wait_s` (only with waiters), and per waiter
  `waited_s`, all optional in [the schema](docs/status.schema.json). Ages are measured to the
  report's own `time`.
- Conformance test T6 guards first-in-first-out admission when newcomers arrive after a release: a
  newcomer does not jump a queued waiter, and `--wait 0s` newcomers exit 75 while one is queued.
- A per-run time limit for local runs. The host key `pools.<p>.timeout` (a duration such as `30m`
  or `1h30m`; unset means no limit; `0s` is a config error, 78) and `bitc run --timeout DUR`. The
  flag can only narrow: the effective limit is the shorter of the two, and a `--timeout` longer
  than the pool's is accepted with the pool's value still in force. The clock starts when the
  command starts, so the wait for a slot does not count, and `--detach` jobs are limited the same
  way. At the limit bitc prints `bitc: <pool>: time limit <dur> reached; terminated`, terminates
  the command's process group as for a signal (the leader alone on a terminal; SIGTERM, SIGKILL
  after `grace`) and exits 124, the code `timeout(1)` uses; `result.json` and the history `end`
  line say `outcome = "timed-out"`. A remote run ignores `--timeout`; `remote_limits.timeout`
  limits it.
- `result.json` of a local run and its history `start` and `end` lines now carry `head` (the
  work tree's `git rev-parse HEAD`, taken when the hold starts) and `tree_clean` (true when
  `git status --porcelain` is empty, ignored files excluded); `result.json` also carries `cwd`, the
  run's working directory. Outside a git work tree `head` is empty and `tree_clean` is omitted.
- `bitc run --units <group>=<k>` (repeatable, one per group) replaces the pool's unit count of a
  group for that run only. The group must be one the pool lists, `k` must be 1 to the group's
  units, and a pool may cap it with the new host-only key `pools.<pool>.groups_max.<group>`. A bad
  `--units` exits 64 with one line naming the group and the limit, a bad `groups_max` exits 78
  naming the key, and a remote-only pool refuses the flag (64). Admission is unchanged: units are
  all or none, first in first out by ticket time, and a running hold is never preempted.
- `status` (text and `--json`), `result.json` and the history `start` and `end` lines now show the
  units held per group (`"units": {"cpu": 7}`); a waiting ticket shows the units it asks for.
- The 75 line (and `reason` in `result.json` and the history `starved` line) now says what the run
  wanted and what expired: `STARVED heavy (group cpu busy: wanted 2 of 8 units; waited 1d)`,
  `STARVED gate (slots busy; waited 3h)`, `STARVED lint (queue; waited 10m)`. The wait is the
  pool's, after `--wait`, in the config's duration form. Before, a slot wait printed a bare
  `STARVED <pool>` and a group wait named no units or wait. Other reasons are unchanged.
- `docs/local-heavy-pool.md`: a recipe for one machine with a `cpu` group and gate, heavy, light
  and bench pools.

### Changed

- CI runs in the merge queue (`merge_group`) and is split into named jobs; `make ci` is unchanged
  locally.
- The release workflow's `dry-run` job now runs `make release-check`, and a new `vuln` job runs
  `make vuln`, on pull requests, in the merge queue and on a push to `main`, so the run at the
  release sha is the release gate. `vuln` is advisory on pull requests. `make tools-ci` now also
  installs govulncheck.

### Fixed

- With `[compat]` set, a RunPod launch is now refused when the legacy launch lock
  (`<legacy_dir>/locks/runpod-launch.lock`) cannot be opened or is not taken within
  `launch_wait`, with `legacy launch lock <path>: busy` (or the open error). It is refused as a
  temporary failure like a busy launch lock: nothing is created, no reservation is written, and
  that provider is skipped. The run ends 75 with
  `STARVED <pool> (no provider left: legacy launch lock <path>: busy)` only when no provider is
  left, and runs locally if `local` comes next in the pool's providers. Before, such a launch
  went ahead without the lock and could slip past the spend cap a legacy launcher was checking
  ([#9](https://github.com/Exploded-views/bitc/issues/9)). Only RunPod takes the legacy lock and
  writes the legacy reservation line; other provider types are unaffected.
- On Linux a state or accounting dir on CIFS, SMB2, SMB, 9p, AFS or any FUSE mount (sshfs, rclone,
  s3fs) is now refused (78) like NFS, naming the filesystem (`is on cifs; ...`), because flock
  there is not bitc's exclusion. A local FUSE filesystem is refused too; point `BITC_DIR` at a
  local directory instead. `BITC_DIR` moves the state dir only, not the accounting dir. The
  state-dir 78 message, on macOS too, now ends with
  `set BITC_DIR (or --state-dir) to a local path (in a container, a tmpfs or a named volume)`; the
  accounting-dir message has no hint
  ([#25](https://github.com/Exploded-views/bitc/issues/25)).

### Known issues

- macOS builds still refuse every remote provider (78). macOS as a client to remote providers
  ([#4](https://github.com/Exploded-views/bitc/issues/4),
  [#26](https://github.com/Exploded-views/bitc/issues/26)) is planned for 0.1.5.
- On Linux without a readable `/proc/locks`, `bitc status`, `bitc doctor` and
  `bitc sweep --dry-run` still read pool slot holders with a brief try-lock, so for that moment a
  concurrent admission can find a free slot busy
  ([#24](https://github.com/Exploded-views/bitc/issues/24)); now planned for 0.1.5.
- Sprites stays refused until the catch-all egress deny lands
  ([#6](https://github.com/Exploded-views/bitc/issues/6)).
- A run from a working directory in the high priority lane (`priority.high_cwd` or
  `priority.high_cwd_contains`) can still starve normal runs in the same pool while high runs keep
  overlapping; aging is planned for 0.1.5.

## [0.1.3] - 2026-11-02

### Changed

- The remote accounting directory (`~/.local/state/bitc/account`: the launch lock, ledger and
  reservations behind the spend cap) is now refused like the state dir when it is on a network
  filesystem, with `accounting dir <path> is on NFS; bitc needs a local filesystem for flock`. On
  Linux that means an account dir on NFS: a remote job falls back to local with that reason (or
  exits 69 or 75, as for any remote problem) and launches nothing; `bitc config check` and
  `bitc status` exit 78 (status, on a host with remote providers or unfinished reservations, with
  one line on stderr, as for the state dir); `bitc doctor --remote` prints
  `fail accounting dir: ...` where it used to skip the account-dir checks silently. On macOS a
  filesystem that statfs does not flag `MNT_LOCAL` (FUSE, which the type-name list missed) is now
  refused too, for both the state and accounting dirs.
- `bitc sweep` on a host whose home is on a network filesystem no longer just prints the refusal and
  exits 0. It tears down the resources it can prove orphaned without trusting flock (past their own
  expiry, with a verified owner tag or a ledger launch line), lists every other own resource with
  its age and hourly cost without touching it (a live job on another host sharing the home is never
  killed), reports an expired resource it could not verify or tear down on its own line, writes
  nothing to the accounting dir and skips the git ref sweep, and exits 78 afterwards naming what it
  tore down, listed, kept and failed on, so a sweep timer fails visibly. With no usable install
  secret or an unusable accounting dir it tears down nothing and exits 78. Run `bitc sweep` before
  upgrading such a host, then move the home to a local filesystem.

### Fixed

- On macOS, `bitc config check` now reports an unknown provider name in a pool, as Linux does.
- On macOS, `status`, `doctor` and `sweep --dry-run` no longer make a free lock look busy to a
  concurrent admission (a spurious wait, or with `wait = 0` a spurious STARVED or queue exit)
  or to a legacy `flock -n`. They now read lock holders with `fcntl(F_GETLK)`, which takes no
  lock, instead of a brief `flock` probe. Linux is unchanged.

### Known issues

- On Linux without a readable `/proc/locks` (no procfs, an LSM or seccomp denial, or gVisor),
  `bitc status`, `bitc doctor` and `bitc sweep --dry-run` read pool slot holders with a brief
  try-lock, so for that moment a concurrent admission can find a free slot busy. Linux cannot see
  a flock without taking it; tracked for 0.1.4 in
  [#24](https://github.com/Exploded-views/bitc/issues/24).
- macOS builds still refuse every remote provider: any `[providers.*]` table is a config error
  (78). macOS as a client to remote providers
  ([#4](https://github.com/Exploded-views/bitc/issues/4)) needs the exec-plugin work in
  [#26](https://github.com/Exploded-views/bitc/issues/26), and both are planned for 0.1.4.

## [0.1.2] - 2026-10-30

### Changed

- **Breaking:** a host file named by `--config` or `BITC_CONFIG` must now exist. If it does not,
  every command that reads the config (all but `bitc version`) exits 78 with
  `host file <path> (from --config|BITC_CONFIG) does not exist`, where before it ran silently with
  no host config. A missing default host file (`$XDG_CONFIG_HOME/bitc/bitc.toml`) is still fine:
  built-in defaults apply.

### Fixed

- `bitc cancel` right after `bitc run --detach` no longer signals a supervisor that is still
  starting up. A cancel of a queued job is recorded in `status.json`, and the supervisor reads it as
  it starts and ends the job 128+N without running the command. The 5 s start-up wait is gone.
  `cancel` exits 69 when it cannot read or lock `status.json`, keeps a `--kill` request, and reports
  a job whose supervisor never started as ended.
- A cancel signal (`bitc cancel`, or INT, TERM or HUP to a foreground `bitc run`) that arrived in the
  instant before the command started could be lost, and the command then ran to completion. The
  run now ends 128+N.
- `bitc config check` now runs the state dir's checks, so it exits 78 on an existing state dir
  that is group- or world-accessible, not yours, on a network filesystem, a regular file, or
  has an unreadable, unparsable or newer SCHEMA. It also refuses a state dir that is a
  dangling symlink, or missing under one. That is the same exit (78) `status` and `run` give;
  before, `config check` passed and the next command failed. A state dir that does not exist
  yet still passes, and `config check` does not create it.
- `bitc status` now counts a slot held by a legacy shell-pool caller (`<legacy_dir>/locks/<pool>.<n>.lock`
  under `[compat]`) as held, so the pool line reads `lint: 1/1 slots held` where admission already
  reported STARVED, and lists the holder under the pool. In `status --json` the holder is an
  additive entry in the pool's `holders` with `"legacy": true` (job `"legacy"`, empty `since`,
  `cwd` and `argv`, and `pid` 0 when the lock file holds none); `version` stays `"1"` and the
  report-level `legacy` list is unchanged
  ([#15](https://github.com/Exploded-views/bitc/issues/15)).

## [0.1.1] - 2026-10-29

### Changed

- **Breaking:** remote providers are off by default behind `[host] experimental_remote`. Without
  it in the host file, any `[providers.<type>]` table, or a pool naming a provider other than
  `local`, is a config error, so every command (`run`, `status`, `sweep`, `doctor`, `config
  check`, ...) now exits 78 on such a config, pointing at the README's known issues. A repository
  file cannot set the key and no environment variable does. `bitc doctor` warns while it is on.
  On a host whose accounting dir holds unfinished remote jobs, and for `sweep` and
  `doctor --remote`, the error adds a line: set the flag and run `bitc sweep` to clean up what an
  earlier version left. With no provider of that type configured, `bitc doctor` warns and
  `bitc sweep` prints the same hint.
  What to do: a host that runs jobs on a remote provider adds `experimental_remote = true` under
  `[host]` in the host file (a repository file cannot set it). A host that uses only the local pool
  needs no change.
- **Breaking:** Sprites jobs are refused in this release: with a `[providers.sprites]` table or a
  pool naming it, every command except `bitc sweep` and `bitc doctor --remote` exits 78
  (including `run`, `status`, `doctor`, `config`, `wait`, `logs` and `cancel`; `version` reads no
  config), even with `experimental_remote`, because its network policy does not restrict egress
  yet and a job would receive the forwarded environment and the deploy key
  ([#6](https://github.com/Exploded-views/bitc/issues/6)). The refusal comes before any token or
  deploy key file is read. With `experimental_remote`, `bitc sweep` and `bitc doctor --remote` still clean up
  Sprites left by 0.1.0, through a handle that can only list them, check their owner tag and
  delete this install's; the sweep timer keeps working.
  What to do: move Sprites pools to `local` or another provider, and remove the
  `[providers.sprites]` table and any pool naming it. To clean up Sprites a 0.1.0 install left
  behind, keep the table for now, set `experimental_remote = true`, run `bitc sweep`, then remove
  the table.
- The README is now a short landing page: install, a local quickstart the test suite runs, how a run
  is placed, exit codes, status and known issues. Install details, macOS status, providers,
  configuration, a comparison with other tools and the FAQ moved to [docs/install.md](docs/install.md),
  [docs/providers.md](docs/providers.md), [docs/configuration.md](docs/configuration.md),
  [docs/comparison.md](docs/comparison.md) and [docs/faq.md](docs/faq.md).

### Fixed

- `bitc run` no longer loses the process record of a command that exits at once: its pid and
  start time were read after the command could already have been reaped, so a very short command
  (or a loaded host) left the slot's hold without them. They are now read before the command is
  waited on.
- The shipped repository example (`examples/config/repo.bitc.toml`) declared
  `min_version = "1.0.0"`, so a 0.1.0 release build refused it with exit 78; it now declares
  `"0.1.0"`, and every shipped example is checked against a release-stamped build.
- History lines stay a single atomic write (at most 4 KiB after JSON escaping): a long reason, cwd,
  resource, and as a last resort pool, job, provider or sha, is cut at a character boundary and
  marked ` [truncated]`; argv is shortened as before and sets `argv_truncated`.
- A tool archive's symlink can no longer resolve outside the tool dir by climbing through another
  of the archive's links (`sub/s -> ..`, then `sub/u -> s/../..`): a `..` in a link target is
  allowed only before its first name. Writes through links were already refused.
- On an ssh host, the `check-host --doctor` probes (including the reachability-key probe) and the
  job launcher no longer fall back to uid or gid 0 (root), or wrap to it, when an account's ids do
  not parse: a bad id, root's, or one outside 1..4294967294 is an error.

## [0.1.0] - 2026-10-26

### Security

- Built with Go 1.27.3, which fixes GO-2026-6809 (crypto/x509 now distrusts compromised
  intermediate certificates; bitc reaches it through TLS handshakes to provider APIs).

### Added

- The local gate: named pools with N slots, FIFO tickets, priority lanes, groups shared across
  pools, nested holds, and a memory floor for admission. No daemon: state is files and `flock(2)`
  locks.
- Commands `run`, `status`, `wait`, `logs`, `cancel`, `sweep`, `doctor`, `config` and `version`,
  including detached jobs (`run --detach`, `wait`) and `status --json`
  ([schema](docs/status.schema.json)).
- Exit codes that separate "try again" (75) from the command's own result, with 64, 66, 69, 78
  and 124 for the other cases ([docs/exit-codes.md](docs/exit-codes.md)).
- Two config layers: a host file and a repository `.bitc.toml` that can only narrow the host's
  limits; strict decoding and `bitc config check`.
- Remote providers, all experimental and none proven live yet: `ssh`, `runpod`, `sprites` and
  exec plugins. Sprites (a fresh microVM per job, for parallel scale-out) is not enabled yet: its
  egress allow-list is not proven enforced and its exec stream is not yet reliable; bitc does not
  refuse it yet, so do not configure it for real work until a release enables it
  (`bitc-provider-<type>`, pinned by path and sha256). They share a daily spend cap, a live-job
  limit, a ledger and a circuit breaker, with fallback to the local machine before a job starts.
- `bitc sweep` and `bitc doctor --remote` to find and clean up leaked remote resources, and a
  systemd timer recipe ([docs/sweep-timer.md](docs/sweep-timer.md)).
- A conformance suite with a register of behaviours (`conformance/behaviours.toml`).
- Release pipeline configuration (GoReleaser) for linux and darwin, amd64 and arm64, with sha256
  checksums.
- macOS client builds (darwin arm64 and amd64): local pools, detached jobs, `status`, `wait`,
  `logs`, `cancel`, `doctor` and `config`, cross-built and smoke-tested on a macOS runner in CI.
  Linux-only, refused on macOS with one line ([full parity: issue #3](https://github.com/Exploded-views/bitc/issues/3)):
  - memory admission (a pool's `memory` key; config error 78);
  - remote providers (`ssh`, `runpod`, `sprites`, exec plugins; any `[providers.*]` table is a
    config error 78), and with them `sweep` and `doctor --remote`;
  - the remote agent and the plugin exec shim (`bitc __agent`, `bitc __plugin-exec`; exit 69);
  - the parent-death signal (a command outlives a SIGKILLed bitc), the inotify wake-up (waiters
    re-check every `poll`), the read-only `/proc/locks` view in `status` (a brief `flock` probe
    instead), and the last-byte check of a detached log (an empty line may precede `__EXIT__`).
- Project documentation, contribution guide, code of conduct and security policy.

### Fixed

- The agent now keeps inherited file descriptors out of the job and its setup steps. Found by the
  first public CI run; covered by a regression test that leaks fds into the agent.

### Known issues

- Remote providers' spend accounting was still being hardened in this release: same-named
  concurrent jobs in one pool can collide, and some interrupted-create paths can leave a resource
  unpriced until its expiry. Local pools are not affected.
- This release predates the `experimental_remote` switch (0.1.1): it rejects the key as unknown
  (exit 78) and runs configured remote providers without it, Sprites included. Configure remote
  providers on 0.1.0 only with the cautions above in mind. To clean up Sprites left by 0.1.0 on a
  later release, keep the `[providers.sprites]` table, set `experimental_remote = true` under
  `[host]` and run `bitc sweep`: it only lists Sprites, checks their owner tag and deletes this
  install's.
