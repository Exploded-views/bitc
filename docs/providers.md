# Providers

A **provider** is a place where a command can run. A pool lists the providers it may use, in
order, for example `providers = ["runpod", "local"]`. [concepts.md](concepts.md#providers) explains
selection and fallback; [spec.md](spec.md) section 8 has every rule.

## Remote providers are opt-in

Remote providers are experimental and off by default: the host file must opt in with
`experimental_remote = true` under `[host]`, or any `[providers.<type>]` table (or a pool naming
one) is a config error (exit 78; see [Known issues](../README.md#known-issues)). A repository file
cannot set it and no environment variable does. This holds on every OS: an exec plugin on macOS
needs the switch too, and the built-in `ssh`, `runpod` and `sprites` tables are refused there
whatever it says.

```toml
[host]
experimental_remote = true
```

The switch exists from 0.1.1. The v0.1.0 release rejects it as an unknown key (exit 78) and
accepts provider tables without it; the cautions in [Known issues](../README.md#known-issues)
apply to it all the same.

## What every remote provider shares

Remote jobs take no local slot, need the host to allow them, and share the same safety rails: a
daily spend cap per priced provider account (an unpriced `ssh` host has none), a live-job limit, a ledger and a circuit breaker. A job
that has not started remotely falls back to the next provider in the pool's list (by default;
the host-wide `[remote_limits] on_failure = "stop"` ends the run instead). Once a remote job has started it never falls back to another provider: an
infrastructure failure after that point is exit 75.

## The providers

| Provider | Where the job runs | State |
| --- | --- | --- |
| `local` | this machine, in a slot | stable, built in |
| `runpod` | a RunPod pod created for the job and deleted afterwards | experimental: tested against a fake API and proven live on CPU pods earlier; a live re-proof of the release path is pending |
| `sprites` | a fresh microVM (Fly Sprite) for every job | jobs **refused in this release** (exit 78, even with `experimental_remote`), see [#6](https://github.com/Exploded-views/bitc/issues/6): the network policy bitc sets is now correct (it ends in a deny-all rule), but enabling Sprites jobs is still tracked there. With `experimental_remote`, `bitc sweep` still cleans up Sprites left by 0.1.0 (list, owner check, delete only) |
| `ssh` | a Linux machine you own, over ssh | experimental: implemented and tested against fakes and, in maintainer-run tests, a real sshd. Host setup: [ssh-host.md](ssh-host.md) |
| exec plugin | anything, through an executable `bitc-provider-<type>` pinned by path and sha256 | experimental: [writing-a-provider.md](writing-a-provider.md), [provider-author-guide.md](provider-author-guide.md), [plugin-protocol.md](plugin-protocol.md) |

## RunPod: fallback CPU types

A `[providers.runpod]` size names one CPU type. When RunPod has no capacity of that type, list
others to try in order, each with its own `vcpu` and price:

```toml
sizes = { cpu8 = { cpu_type = "cpu3c", vcpu = 8, usd_per_hour = 0.24, fallback = [
  { cpu_type = "cpu5c", vcpu = 8, usd_per_hour = 0.30 },
] } }
```

A fallback is tried only when the answer is "no capacity"; any other error ends the create. The
cap check assumes the dearest type of the list, and the ledger books the type that was created.
The list has one to four entries, each with exactly `cpu_type`, `vcpu` and `usd_per_hour` (> 0),
and no repeated `cpu_type`. Details: [spec.md](spec.md) section 8.7.

## RunPod: data centres

`data_centers = ["US-TX-3", "US-KS-2"]` in `[providers.runpod]` is an ordered list of one to eight
data centres to create in (`data_center = "<id>"` is its one-entry form; setting both is an
error). An ID is checked by shape only, `[A-Z0-9][A-Z0-9-]{1,31}`, with no repeats: RunPod
publishes no ID format, and it refuses an ID it does not know, which ends the create.

Each create attempt names one data centre. The walk is type-major: the preferred CPU type is
tried in every data centre in order, then the first fallback type in every data centre, and so
on. Price is the first preference, so a cheaper type is never skipped for a nearer centre;
RunPod prices a CPU type per vCPU, the same in every data centre, so the spend cap and the
ledger work as in the section above. As with fallback types, only a "no capacity" answer moves
on; any other error ends the create. With no data centres set, RunPod chooses one.

A pool can set its own list, which replaces the provider's for that pool, and can require US
data centres (host file only):

```toml
[pools.heavy]
providers = ["runpod"]
remote_limits = { size = { runpod = "cpu8" }, us_only = true, data_centers = { runpod = ["US-TX-3", "US-KS-2"] } }
```

`us_only = true` is a fail-closed check, never a filter: every data centre in effect for the
pool (its own list, else the provider's) must have an ID starting with `US-`, the prefix RunPod
gives its US data centres, and any other ID (for example `CA-MTL-1`) is a config error (exit 78)
naming the pool and the ID. A `us_only` pool with no data centres in effect is also exit 78,
since RunPod would otherwise choose one anywhere.

## RunPod: how often a job is watched

`log_interval` (default `"30s"`) and `status_interval` (default `"60s"`) in `[providers.runpod]`, each
5 s to 5 min, set how often bitc reads a running pod's log and status from RunPod's API, which counts
these reads against the account's quota.

## RunPod: cost centre

To have every pod bitc creates attributed to one RunPod cost centre, set its id in the host file:

```toml
[providers.runpod]
cost_center = "<id>"
```

The id is 1 to 64 of `a-z` and `0-9`. RunPod's create call cannot name a cost centre, so right
after a create bitc attributes the pod in a second call and reads it back. If that fails for any
reason, the pod is deleted and the call ends 75 (STARVED): the create already carried the job's
input, so there is no retry and no fallback to another provider or to local. A refused attach
(401, 403, 404 or 409: the key lacks the billing write scope, there is no such cost centre, or the
pod is already in another one) pauses the provider like other unavailable errors. Any other
failure ends that call 75 and does not count toward the breaker, which counts failures after the
job began. The error ends `pod deleted`, or `pod not confirmed
gone` when the delete itself failed (bitc's teardown then tries the pod again by id).

One gap remains: if the delete fails, or bitc is killed between the create and the attribution,
the pod stays unattributed and bills in the default cost centre until bitc's teardown, the
agent's self-delete or `bitc sweep` removes it.

With no `cost_center` there is no extra call. Details: [spec.md](spec.md) section 8.7.

## Extra pod environment (RunPod)

`pod_env = { NAME = "value" }` in `[providers.runpod]` adds variables to the pod's environment when
it is created. It is a host-file key: a repository file that sets it is refused (exit 78). Up to 16
entries; a name is `[A-Z][A-Z0-9_]{0,63}` and may not be `PATH`, `HOME`, `SHELL`, `USER`,
`PUBLIC_KEY`, `JUPYTER_PASSWORD`, `WGETRC`, `XDG_CONFIG_HOME`, `IFS`, `SYSTEM_WGETRC`,
`OPENSSL_CONF`, `OPENSSL_MODULES`, `SSLKEYLOGFILE`, `GLIBC_TUNABLES`, `HOSTALIASES`,
`RES_OPTIONS`, `TMPDIR`, `ENV`, `BASH_ENV`, `LOCALDOMAIN` or `PS4`, start with `BITC_`,
`RUNPOD_`, `LD_`, `SSH_`, `SSL_`, `GIT_`, `GO`, `CGO_`, `CURL_` or `MALLOC_`, or end with
`_PROXY`. A value is at most 256 bytes, with no control character and
no `{{`. The job does not see these variables: they belong to the pod, not to the command.
`bitc config explain` shows the names with `<redacted>` values, and an error names the key, never
the value. [spec.md](spec.md) section 8.7 has the rules.

## Code upload (RunPod)

`transport = { kind = "upload" }` in `[providers.runpod]` sends the job's commit to the pod
itself instead of having the pod fetch a pushed ref. The default, `git-push`, is unchanged.

With `upload`, bitc builds a git bundle of exactly the job's commit before it creates the pod (a
bundle over `max_bundle`, default 1GiB, or a repository with no commit makes the job ineligible and
creates nothing). The create request carries only the bundle's length, hash and ref name. No
`deploy_secret` or clone URL is needed, no ref is pushed to any forge, and no forge credential
reaches the pod. Once the pod's agent has started, bitc sends the bundle in one `PUT` to the pod's
results server with the job's bearer token. It sends it again after a network error, and while the
proxy answers for the pod or asks for a pause, until the start timeout or for 10 minutes at most.
The agent checks the bundle's length and hash and checks the commit out as the job user. A
wrong-length or wrong-hash upload is refused and may be sent again; a second one after a good one
is refused (409), and bitc counts that as delivered.

The agent waits up to 10 minutes after boot for the bundle (never past the job's deadline). If it
does not arrive, or the pod refuses it, the job fails as an infrastructure setup failure: the pod
is deleted, bitc exits 75 and nothing falls back to another provider. The bundle file is a private
temporary file under bitc's accounting directory; bitc removes it as soon as it is sent and when the
pod is deleted. `upload` cannot be combined with an agent that the pod builds itself
(`agent = { source = "build", commit, image, sha256 }`); a `module_dir` build is fine.

## Running them safely

Remote providers leave resources that cost money if a job dies at the wrong moment, so run
`bitc sweep` every 15 minutes from a timer ([sweep-timer.md](sweep-timer.md)) and check setup
with `bitc doctor --remote`. [threat-model.md](threat-model.md) says what bitc defends against
and what it does not.

Complete host and repository files with a provider are in
[examples/config/](../examples/config/), [examples/node-monorepo/](../examples/node-monorepo/) and
[examples/python-monorepo/](../examples/python-monorepo/). Every key is in
[config-reference.md](config-reference.md).
