// Package config loads and merges bitc's TOML files (spec 5). model.go is the effective
// configuration every other package reads.
package config

import "time"

// Flags are bitc's global flags (spec 3).
type Flags struct {
	ConfigFile string // --config
	StateDir   string // --state-dir
	Verbose    int    // -v (repeatable)
	JSON       bool   // --json
}

// LoadOptions are Load's inputs.
type LoadOptions struct {
	Flags Flags
	Env   []string // the caller's environment, KEY=VALUE
	Cwd   string   // os.Getwd() of the caller

	RepoFile string // `config check --repo FILE`: use FILE as the repo file
	// Cleanup: the caller is sweep or doctor --remote, so a refusal for remote providers says how
	// to clean up what an earlier version left.
	Cleanup bool
}

// RunFlags are the narrowing flags of `bitc run` (spec 3.1, 5.3).
type RunFlags struct {
	Wait      string         // --wait raw value, "" if absent
	Timeout   string         // --timeout raw value, "" if absent
	Local     bool           // --local
	Provider  string         // --provider P
	Artifacts *[]string      // --artifacts a,b (nil if absent)
	Units     map[string]int // --units G=K, group canonical (nil if absent)
}

// Size is a byte count ("<int><KiB|MiB|GiB|TiB>").
type Size int64

// Micros is US dollars in micro-dollars.
type Micros int64

// Template is a string with {name} substitutions (spec 5.7).
type Template struct{ Raw string }

// Vars are the values templates may use; integer vars are decimal strings.
type Vars map[string]string

// Effective is the merged, validated configuration for one invocation.
type Effective struct {
	HostFile   string // "" if no host file exists
	RepoFile   string // "" if no repo file applies
	Worktree   string // canonical work-tree top (5.1)
	WT8        string // 8 hex of sha256(Worktree)
	Cwd        string // canonical cwd
	LogicalCwd string // $PWD when it names Cwd, else Cwd

	Host         Host
	Pools        map[string]*Pool // canonical name -> pool
	Groups       map[string]Group
	Priority     Priority
	Detach       Detach
	RemoteLimits RemoteLimits
	Providers    map[string]*Provider // provider type -> section
	Repos        []RepoGrant
	Grant        *RepoGrant  // first [[repos]] entry matching Worktree, or nil
	Remote       *RepoRemote // the repo's [remote] table, or nil
	Vars         Vars        // merged [vars], host wins
	Compat       *Compat
	Test         *Test
	EnvProvider  string            // BITC_PROVIDER ("" or "local")
	EnvArtifacts *[]string         // BITC_ARTIFACTS (nil if unset)
	GlobalFlags  Flags             // the global flags Load was given
	LogLevel     string            // BITC_LOG: "info" (default), "debug" or "quiet" (1.2b sets it; -v raises info to debug, 1.7)
	Sources      map[string]string // effective key -> "default" | file path | "env BITC_X" | "flag --x"
	Secrets      []string          // credential values loaded, for redaction

	DefaultPool *Pool // template for ad-hoc pools when Host.UnknownPools == "default"

	Warnings []string // non-fatal config notes, one line each; `config check` prints them to stderr
	run      runState
	// spritesRefused: the host configures or names sprites, which this release refuses (sprites.go)
	spritesRefused bool
	// spritesCleanup: the same, for a cleanup: sprites is decoded CleanupOnly
	spritesCleanup bool
	// platformRefused: off Linux, the [providers.<type>] tables, refused without being decoded
	platformRefused []string
}

type Host struct {
	StateDir          string
	Poll              time.Duration
	MemoryFloor       Size
	ReservationWindow time.Duration
	IOPressureMax     float64 // percent of PSI io "full avg60" (0 to 100); 0: pools without their own key do no IO admission
	UnknownPools      string  // "refuse" | "default"
	Grace             time.Duration
	MaxSignalWait     time.Duration
	HistoryMax        Size
	Retention         time.Duration
	// ExperimentalRemote: [host] experimental_remote, the opt-in remote providers need. Host file
	// only: no repo key and no BITC_* variable sets it.
	ExperimentalRemote bool
}

// Pool: RemoteDCs is the pool's ordered data-centre list per provider type
// (remote_limits.data_centers), which replaces the provider's own; RemoteUSOnly is
// remote_limits.us_only, a check that every RunPod data centre in effect starts with US-.
type Pool struct {
	Name             string
	AdHoc            bool
	Slots            int
	Wait             time.Duration
	Timeout          time.Duration  // 0: no limit on a local run
	Memory           Size           // 0: no memory admission
	IOPressureMax    *float64       // the pool's own io_pressure_max (percent); nil: the host's (IOPressureLimit)
	Groups           map[string]int // group -> units consumed
	GroupsMax        map[string]int // group -> most units a run may ask for with --units (absent: the group's units)
	Providers        []string       // effective list, host order
	DefaultsEnvUnset []string       // [defaults].env_unset (both layers): applied first
	EnvDefault       map[string]Template
	Env              map[string]Template
	EnvUnset         []string // pool env_unset (both layers): applied after Env
	Refuse           []RefuseRule
	OnSignal         string // "terminate" | "forward-and-wait"
	Hooks            Hooks
	RemoteSize       map[string]string // provider type -> size key
	RemoteDCs        map[string][]string
	RemoteUSOnly     bool
	RemoteTimeout    time.Duration
	Remote           *PoolRemote // repo [pools.<p>.remote], nil if absent
	Container        *Container  // host [pools.<p>.container]: run local commands in a container, nil if absent
}

// IOPressureLimit is the pool's effective io_pressure_max in percent: its own key if set (0 turns
// the check off for this pool), else the host's. 0 means no IO pressure admission.
func (p *Pool) IOPressureLimit(h Host) float64 {
	if p.IOPressureMax != nil {
		return *p.IOPressureMax
	}
	return h.IOPressureMax
}

type Hooks struct {
	PreRun  []Hook // host first
	PostRun []Hook // host first
	Env     *Hook  // at most one
	Wrap    []WrapRule
}

type Hook struct {
	Name       string // "pre_run" | "env" | "post_run"
	Argv       []Template
	Timeout    time.Duration
	RefuseExit []int
	Layer      string // "host" | "repo"
}

type WrapRule struct {
	WhenWorktree string // glob
	Argv         []Template
}

type RefuseRule struct {
	Tool             string
	When             string // "always" | "repo-wide"
	UnlessArgs       []string
	SkipOptionValues []string
	NpmScript        []string
	ArgvPrefix       []string
	Reason           string
}

type Group struct {
	Name  string
	Units int
}

type Priority struct {
	HighCwdContains []string
	HighCwd         []string
	// Aging is how long a normal ticket waits before it queues with the high tickets by arrival
	// time (priority.aging); 0 turns aging off.
	Aging time.Duration
}

type Detach struct{ WaitTimeout time.Duration }

type RemoteLimits struct {
	Worktrees       []string
	ForwardEnvAllow []string
	ForwardEnvForce []string
	OnFailure       string // "next" | "stop"
}

type Provider struct {
	Type  string
	Fixed bool // fixed capacity: slots, no API key (providers delta C.3)
	// CleanupOnly: jobs of this type are refused in this release (sprites); a cleanup (sweep,
	// doctor --remote) may only list, owner-check and delete its resources, through the type's
	// provider.Factory.NewCleaner, never New.
	CleanupOnly  bool
	NamePrefix   string
	APIKey       string // never printed
	APIKeyFile   string
	DailyUSD     Micros
	MaxLive      int
	LaunchWait   time.Duration
	StartTimeout time.Duration
	Breaker      Breaker
	Transport    Transport
	Agent        Agent
	Artifacts    ArtifactLimits
	// FallbackUntil is the effective fallback boundary, "resource" or "attach" (spec 8.2): the
	// host key fallback_until, never later than the type's declaration (FallbackCap).
	FallbackUntil string
	FallbackCap   string
	// SendEnv is the effective caller-env level, "none", "forwarded" or "forced" (providers delta
	// S.2); SendEnvSource is "default" or "host". MultiJob: the type's resources serve more than
	// one job (S.4).
	SendEnv       string
	SendEnvSource string
	MultiJob      bool
	Raw           map[string]any // provider-specific keys, decoded by the provider (8.5)
	Endpoints     []string       // hosts the provider talks to (8.1), for the [test] gate
	// Plugin is set for a plugin type (spec 8.5, providers delta A.2): the pinned executable.
	// Sizes then holds the required host price per size (A.7.1) and SizesRaw the sizes table as
	// decoded, both passed to the plugin's configure.
	Plugin   *PluginPin
	Sizes    map[string]Micros
	SizesRaw map[string]any
}

// PluginPin is the host-only plugin table of a provider section (A.2): an absolute path and a
// sha256, env names passed through, and secret files read at spawn and sent on fd 3.
type PluginPin struct {
	Path        string
	SHA256      string
	EnvPass     []string
	SecretFiles map[string]string // name -> file (home expanded), 0600 and owned by the user
}

type Breaker struct {
	Failures int
	Window   time.Duration
}

type Transport struct {
	Remote     string
	RefPrefix  string
	KnownHosts string // OpenSSH known_hosts text
	// Kind is TransportGitPush (the default) or TransportUpload (ssh and runpod only: the commit
	// goes to the host as a git bundle, on the gate session for ssh, by a PUT to the pod's results
	// server for runpod). MaxBundle bounds that bundle.
	Kind      string
	MaxBundle Size
}

// The transport kinds, and the bounds of transport.max_bundle.
const (
	TransportGitPush = "git-push"
	TransportUpload  = "upload"
	DefaultMaxBundle = Size(1 << 30)
	MaxBundleLimit   = Size(8 << 30)
)

type Agent struct {
	Source string // "release" | "url" | "build"
	URL    string
	Path   string
	Commit string // build: the pinned commit of the job repo (40 hex)
	Image  string // build: the pod image, <name>@sha256:<64 hex>
	SHA256 string // build: the sha256 the built binary must have
	// Paths maps an architecture to the local file whose sha256 is sent (source = "url"); the
	// legacy Path is folded into Paths["amd64"] at load.
	Paths map[string]string
	// ModuleDir is a bitc source tree the host builds the agent from (source = "build" without
	// commit, image and sha256; providers delta C.4 item 3).
	ModuleDir string
}

type ArtifactLimits struct {
	MaxCompressed Size
	MaxUnpacked   Size
	MaxEntries    int
}

type RepoGrant struct {
	Match         string
	Config        string
	CloneURL      string
	DeploySecret  string
	DeployKeyFile string // ~ expanded; a 0600 file owned by the user (checked at load; may not exist yet)
	RootSteps     bool
}

type RepoRemote struct {
	ForwardEnv    []string
	ForbidIgnored []string
	AllowIgnored  []string
	Env           map[string]Template
	EnvUnset      []string
	Packages      []string
	Tools         []Tool
	Setup         []Step
	Services      []Service
}

type PoolRemote struct {
	Allow     [][]string
	Artifacts []Artifact
	Timeout   time.Duration
	Env       map[string]Template
	EnvUnset  []string
	Arch      []string // linux architectures the pool's jobs may run on; default ["amd64"] (spec 8.4)
}

// Tool is a sha256-pinned download; Arch is "amd64" or "arm64" (default "amd64").
type Tool struct{ Name, Arch, URL, SHA256 string }

type Step struct {
	Name  string
	RunAs string // "root" | "job"
	Argv  []string
}

type Service struct {
	Name         string
	RunAs        string
	Argv         []string
	Ready        []string
	ReadyTimeout time.Duration
}

type Artifact struct {
	Path    string
	Replace bool
}

type Compat struct {
	LegacyDir  string
	HoldEnv    string
	NamePrefix string
	Groups     map[string]string // bitc group -> legacy lock stem
	Flock      map[string]Flock  // pool -> one-lock-file shell pool ([compat.flock.<pool>])
}

// Flock names the files of a shell pool built on one lock file (spec 12.2).
type Flock struct {
	Lock string // flock(1) target of bare callers
	Gate string // turnstile taken before Lock
	Slot string // slot file template, "{n}" is the slot number
	// Exclusive: the pool holds Gate and Lock exclusive and takes no slot file (a bench); default
	// false, a normal pool.
	Exclusive bool
}

type Test struct {
	ProcfsRoot    string
	TimeScale     float64 // (0, 1]; 0 means 1
	HTTPResults   bool
	AgentURL      string
	AccountingDir string
	// FixedSecrets makes the job's B, K and M fixed values (see remote.jobSecrets), so a suite that
	// cannot see them in the clear can still look for them in what a plugin or fake recorded.
	FixedSecrets bool
	// SSHExec = "local" makes the ssh provider run the executable SSHGate (with SSHRoot as the
	// fake host's state) instead of the system ssh client (providers delta C.11, sshfake).
	SSHExec, SSHGate, SSHRoot string
	// SSHSshd names the program doctor runs in place of `sshd -T` for the tunnel account check
	// (providers delta C.6.3), so a test needs no root and no sshd.
	SSHSshd string
	// AllowSprites: [test] allow_sprites, the sprites refusal's test-only bypass (spritesRefused).
	AllowSprites bool
}

// Scale applies [test] time_scale to a duration bitc waits on.
func (e *Effective) Scale(d time.Duration) time.Duration {
	if e == nil || e.Test == nil || e.Test.TimeScale <= 0 || e.Test.TimeScale >= 1 {
		return d
	}
	return time.Duration(float64(d) * e.Test.TimeScale)
}
