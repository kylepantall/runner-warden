// Package config loads and validates an instance's config.toml.
package config

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/docker/go-units"

	"github.com/kylepantall/runner-warden/internal/core"
	"github.com/kylepantall/runner-warden/internal/naming"
)

// SchemaVersion is bumped on incompatible config changes.
const SchemaVersion = 1

// Size is a byte count written as "22GiB", "512MiB", ...
type Size int64

// UnmarshalText parses a human size such as "8GiB".
func (s *Size) UnmarshalText(b []byte) error {
	v, err := units.RAMInBytes(string(b))
	if err != nil {
		return fmt.Errorf("invalid size %q: %w", b, err)
	}
	*s = Size(v)
	return nil
}

// MarshalText renders the size in human form.
func (s Size) MarshalText() ([]byte, error) { return []byte(units.BytesSize(float64(s))), nil }

// Duration is a time.Duration written as "40m", "6h", ...
type Duration time.Duration

// UnmarshalText parses a Go duration string.
func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", b, err)
	}
	*d = Duration(v)
	return nil
}

// MarshalText renders the duration as a Go duration string.
func (d Duration) MarshalText() ([]byte, error) { return []byte(time.Duration(d).String()), nil }

// D returns the value as a time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

// Config is the on-disk runner-warden configuration.
type Config struct {
	SchemaVersion int    `toml:"schema_version"`
	Prefix        string `toml:"prefix"`
	Instance      string `toml:"instance"`
	StateDir      string `toml:"state_dir"`
	CacheDir      string `toml:"cache_dir"`
	LogLevel      string `toml:"log_level"`
	ControlGroup  string `toml:"control_group"` // group owning the control socket (0660)

	GitHub    GitHub    `toml:"github"`
	Limits    Limits    `toml:"limits"`
	Linux     Linux     `toml:"linux"`
	Windows   Windows   `toml:"windows"`
	MacOS     MacOS     `toml:"macos"`
	Hang      Hang      `toml:"hang"`
	Stale     Stale     `toml:"stale"`
	ImageGC   ImageGC   `toml:"image_gc"`
	AutoCache AutoCache `toml:"auto_cache"`
	Caches    []Cache   `toml:"cache"`
	Costs     []Cost    `toml:"cost"`
	Targets   []Target  `toml:"target"`
}

// GitHub holds credentials settings.
type GitHub struct {
	TokenFile string `toml:"token_file"`
}

// Limits bounds resource use across all jobs.
type Limits struct {
	MemoryBudget     Size     `toml:"memory_budget"`     // hard ceiling for all jobs (slice MemoryMax)
	SwapMax          Size     `toml:"swap_max"`          // slice MemorySwapMax
	ReservedCores    string   `toml:"reserved_cores"`    // e.g. "0-1"
	MaxRunners       int      `toml:"max_runners"`       // 0 = unlimited
	DefaultJobMem    Size     `toml:"default_job_mem"`   // cost when nothing better is known
	LightThreshold   Size     `toml:"light_threshold"`   // jobs at or below may overtake
	RunnerOverhead   Size     `toml:"runner_overhead"`   // idle runner footprint
	HoldMax          Duration `toml:"hold_max"`          // a job held this long gets a parked runner
	AdmissionTimeout Duration `toml:"admission_timeout"` // hook wait before failing a job
	Lanes            int      `toml:"lanes"`             // lane scale sets per (target, OS)
	ReserveAfter     Duration `toml:"reserve_after"`     // oldest held job older than this blocks heavier overtakers
	HolGrace         Duration `toml:"hol_grace"`         // all lanes held this long => promote a parked runner
	MaxParked        int      `toml:"max_parked"`        // parked runners allowed host-wide
	ExternalReserved Size     `toml:"external_reserved"` // memory used outside the ledger
	// CPUBudget is how many logical CPUs jobs may reserve between them; 0 =
	// every logical CPU outside reserved_cores, negative = CPU unchecked.
	CPUBudget      float64 `toml:"cpu_budget"`
	DefaultJobCPUs float64 `toml:"default_job_cpus"` // CPU cost when no rule sets one
	// CPUOvercommit lets jobs reserve this many times cpu_budget between
	// them: reservations are worst cases, and jobs rarely use all their CPUs
	// at once. 1 (the default) admits strictly; memory is never overcommitted.
	CPUOvercommit float64 `toml:"cpu_overcommit"`
}

// Linux configures the Docker backend.
type Linux struct {
	Enabled      bool   `toml:"enabled"`
	Image        string `toml:"image"`
	DockerSocket string `toml:"docker_socket"`
	RunnerUID    int    `toml:"runner_uid"`
	TmpfsSize    Size   `toml:"tmpfs_size"`
	OOMScoreAdj  int    `toml:"oom_score_adj"`
	// AllowedBinds are host paths (absolute, not "/") jobs may bind-mount
	// beyond the runner dir and the cache paths.
	AllowedBinds []string `toml:"allowed_binds"`
	// PersistentNames are path.Match globs on container names. A job that
	// creates a container with a matching name gets one that outlives the
	// runner and stays reachable from every runner of this instance.
	PersistentNames []string `toml:"persistent_names"`
	// AllowedImages are path.Match globs on image refs. A repo may pick its
	// runner image in .github/runner-warden.yml only when the image matches
	// one; empty disables repo-chosen images.
	AllowedImages []string `toml:"allowed_images"`
	// SSHKeyFile is the key used to reach [[linux.host]] machines; default
	// windows.ssh_key_file.
	SSHKeyFile string `toml:"ssh_key_file"`
	// Builds are runner images runner-warden builds itself: the runner image
	// plus apt packages. A [[cost]] image naming one gets it, on this host
	// and on every [[linux.host]].
	Builds []LinuxBuild `toml:"build"`
	// Hosts are separate Linux machines (or WSL distros) running Docker and
	// the runner-warden binary. Jobs overflow to them when this host's budget
	// is full; they use none of this host's memory or CPU.
	Hosts []LinuxHost `toml:"host"`
}

// LinuxBuild is a runner image built FROM linux.image with extra packages.
type LinuxBuild struct {
	Name     string   `toml:"name"`
	Packages []string `toml:"packages"` // apt package names, optionally name=version
}

// BuiltImages maps every build's image tag to its Dockerfile.
func (l Linux) BuiltImages() map[string]string {
	out := map[string]string{}
	for _, b := range l.Builds {
		tag, df := l.build(b)
		out[tag] = df
	}
	return out
}

// ResolveImage turns a build name into its image tag; other refs pass.
func (l Linux) ResolveImage(ref string) string {
	for _, b := range l.Builds {
		if b.Name == ref {
			tag, _ := l.build(b)
			return tag
		}
	}
	return ref
}

// build renders a build's Dockerfile and its tag, which changes with the
// base image or the packages, so an edit means a fresh build.
func (l Linux) build(b LinuxBuild) (tag, dockerfile string) {
	pkgs := slices.Clone(b.Packages)
	slices.Sort(pkgs)
	dockerfile = "FROM " + l.Image + "\nUSER root\n" +
		"RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends " +
		strings.Join(pkgs, " ") + " && rm -rf /var/lib/apt/lists/*\n"
	sum := sha256.Sum256([]byte(dockerfile))
	return "runner-warden-build/" + b.Name + ":" + hex.EncodeToString(sum[:6]), dockerfile
}

// WindowsPackage is software runner-warden keeps installed on every Windows
// VM and host, through winget.
type WindowsPackage struct {
	ID       string `toml:"id"`       // winget package id
	Override string `toml:"override"` // installer arguments (winget --override), e.g. VS workloads
}

// LinuxHost is a Linux machine runner-warden drives over SSH: each operation
// runs "<exec> <binary> agent" with a JSON request on stdin. The daemon
// installs its own binary at Binary when it is missing or another version.
type LinuxHost struct {
	Name    string `toml:"name"`
	Address string `toml:"address"`  // host or host:port (default port 22)
	SSHUser string `toml:"ssh_user"` // default root
	// Exec prefixes every command so it runs as root on the Linux side;
	// default "sudo -n". For WSL behind Windows OpenSSH: "wsl -d Ubuntu -u
	// root --".
	Exec          string   `toml:"exec"`
	Binary        string   `toml:"binary"`         // default /usr/local/bin/runner-warden
	MaxConcurrent int      `toml:"max_concurrent"` // jobs at once; default 2
	Targets       []string `toml:"targets"`        // owners or owner/repo; ["*"] for any
}

// SSHAddr is the host's address with the port filled in.
func (h LinuxHost) SSHAddr() string {
	if _, _, err := net.SplitHostPort(h.Address); err == nil {
		return h.Address
	}
	return net.JoinHostPort(h.Address, "22")
}

// Serves reports whether the host may run jobs for a target.
func (h LinuxHost) Serves(t core.Target) bool {
	return WindowsVM{Targets: h.Targets}.Serves(t)
}

// Windows configures the Windows VM backend.
type Windows struct {
	Enabled       bool        `toml:"enabled"`
	MaxConcurrent int         `toml:"max_concurrent"` // licences; required when enabled
	Image         string      `toml:"image"`          // dockurr/windows
	SSHUser       string      `toml:"ssh_user"`
	SSHKeyFile    string      `toml:"ssh_key_file"`
	RunnerDir     string      `toml:"runner_dir"` // inside the guest
	WorkDir       string      `toml:"work_dir"`   // inside the guest, wiped per job
	RunnerVersion string      `toml:"runner_version"`
	TaskLogon     string      `toml:"task_logon"` // Interactive (default) or S4U
	IdleTTL       Duration    `toml:"idle_ttl"`
	VMs           []WindowsVM `toml:"vm"`
	// Hosts are separate Windows machines reached over SSH. They are always
	// on, use none of this host's memory or CPU and no licence of
	// max_concurrent; each runs one job at a time.
	Hosts []WindowsHost `toml:"host"`
	// Packages are installed (when missing) on every VM and host.
	Packages []WindowsPackage `toml:"package"`
}

// WindowsHost is a Windows machine runner-warden drives over SSH.
type WindowsHost struct {
	Name      string   `toml:"name"`
	Address   string   `toml:"address"`    // host or host:port (default port 22)
	SSHUser   string   `toml:"ssh_user"`   // default windows.ssh_user
	TaskLogon string   `toml:"task_logon"` // default windows.task_logon
	Targets   []string `toml:"targets"`    // as for [[windows.vm]]
	// MaxConcurrent is how many jobs run on the host at once (default 1),
	// each with its own runner install and work dir.
	MaxConcurrent int `toml:"max_concurrent"`
}

// SSHAddr is the host's address with the port filled in.
func (h WindowsHost) SSHAddr() string {
	if _, _, err := net.SplitHostPort(h.Address); err == nil {
		return h.Address
	}
	return net.JoinHostPort(h.Address, "22")
}

// Members returns every VM and host as WindowsVMs, VMs first. A host has
// Remote set and no container, memory or CPUs.
func (w Windows) Members() []WindowsVM {
	out := append([]WindowsVM(nil), w.VMs...)
	for _, h := range w.Hosts {
		out = append(out, WindowsVM{
			Name: h.Name, Targets: h.Targets, Remote: h.SSHAddr(),
			SSHUser: h.SSHUser, TaskLogon: h.TaskLogon, Slots: max(h.MaxConcurrent, 1),
		})
	}
	return out
}

// WindowsVM is one dockurr/windows VM. Each runs one job at a time.
type WindowsVM struct {
	Name       string   `toml:"name"`
	StorageDir string   `toml:"storage_dir"` // VM disk + state (mounted at /storage)
	OEMDir     string   `toml:"oem_dir"`     // first-boot scripts (mounted at /oem)
	Mem        Size     `toml:"mem"`
	CPUs       int      `toml:"cpus"`
	DiskSize   string   `toml:"disk_size"`
	Version    string   `toml:"version"`  // dockurr VERSION, e.g. "11"
	SSHPort    int      `toml:"ssh_port"` // bound to 127.0.0.1 only
	Targets    []string `toml:"targets"`  // owner or owner/repo; "*" = any (required: jobs share a persistent VM)

	// Set by Members for a [[windows.host]], never read from the file.
	Remote    string `toml:"-"` // SSH address of a separate machine
	SSHUser   string `toml:"-"` // overrides windows.ssh_user
	TaskLogon string `toml:"-"` // overrides windows.task_logon
	Slots     int    `toml:"-"` // jobs at once on a host; a VM runs one
}

// JobSlots is how many jobs the member runs at once.
func (v WindowsVM) JobSlots() int { return max(v.Slots, 1) }

// IsRemote reports a [[windows.host]] member.
func (v WindowsVM) IsRemote() bool { return v.Remote != "" }

// Container is the Docker container name of a VM.
func (v WindowsVM) Container(instance string) string { return instance + "-win-" + v.Name }

// Serves reports whether the VM may run jobs for a target.
func (v WindowsVM) Serves(t core.Target) bool {
	for _, s := range v.Targets {
		if s == "*" || s == t.Owner || s == t.String() {
			return true
		}
	}
	return false
}

// MacOS configures macOS runners in tart VMs on separate Macs.
type MacOS struct {
	Enabled       bool      `toml:"enabled"`
	SSHKeyFile    string    `toml:"ssh_key_file"`   // default windows.ssh_key_file
	RunnerVersion string    `toml:"runner_version"` // default: latest actions/runner release
	Hosts         []MacHost `toml:"host"`
}

// MacHost is a Mac runner-warden drives over SSH. Its tart VM stays running
// (keep it up with a launchd agent); each job gets a fresh JIT runner inside
// it, one at a time, started as a launchd job in the guest's GUI session.
type MacHost struct {
	Name     string   `toml:"name"`
	Address  string   `toml:"address"`   // host or host:port (default port 22)
	SSHUser  string   `toml:"ssh_user"`  // the user that owns the tart VM
	VM       string   `toml:"vm"`        // tart VM name
	Tart     string   `toml:"tart"`      // default /opt/homebrew/bin/tart
	GuestUID int      `toml:"guest_uid"` // the guest user's uid; default 501
	Targets  []string `toml:"targets"`   // owners or owner/repo; ["*"] for any
}

// SSHAddr is the host's address with the port filled in.
func (h MacHost) SSHAddr() string {
	if _, _, err := net.SplitHostPort(h.Address); err == nil {
		return h.Address
	}
	return net.JoinHostPort(h.Address, "22")
}

// Serves reports whether the host may run jobs for a target.
func (h MacHost) Serves(t core.Target) bool { return WindowsVM{Targets: h.Targets}.Serves(t) }

// Hang configures hung-job detection.
type Hang struct {
	Idle        Duration `toml:"idle"`
	MaxDuration Duration `toml:"max_duration"`
	NeverJob    Duration `toml:"never_job"`
	Grace       Duration `toml:"grace"`
	RerunOnLoss bool     `toml:"rerun_on_runner_loss"`
}

// Stale configures cancelling stale runs.
type Stale struct {
	CancelClosedPRs     bool     `toml:"cancel_closed_prs"`
	CancelDeletedBranch bool     `toml:"cancel_deleted_branches"`
	Interval            Duration `toml:"interval"`
}

// AutoCache keeps the tool cache and package-manager caches of Linux jobs on
// the machine, so setup-* actions and restores are warm without [[cache]]
// entries. Scope decides who shares one: "repo" (each repo its own, the
// default), "org" (every repo of an owner: warmer, but they must trust each
// other) or "off". The least recently used are removed past MaxSize.
type AutoCache struct {
	Scope   string `toml:"scope"`
	MaxSize Size   `toml:"max_size"`
}

// On reports whether automatic caches are in use.
func (a AutoCache) On() bool { return a.Scope != "off" }

// ImageGC configures image garbage collection.
type ImageGC struct {
	HighWatermark int      `toml:"high_watermark_percent"`
	Interval      Duration `toml:"interval"`
	UnusedFor     Duration `toml:"unused_for"`
}

// Cache is a host directory shared with jobs.
type Cache struct {
	Name          string `toml:"name"`
	HostPath      string `toml:"host_path"`
	ContainerPath string `toml:"container_path"`
	Env           string `toml:"env"`
	Mode          string `toml:"mode"` // shared | pooled
	UID           int    `toml:"uid"`
	GID           int    `toml:"gid"`
	DirMode       string `toml:"dir_mode"` // e.g. "2775"
}

// Cost assigns resources to jobs matching a glob over
// "owner/repo/workflow-file/job-name" (path.Match syntax per segment).
type Cost struct {
	Match       string   `toml:"match"`
	Mem         Size     `toml:"mem"`
	PinnedCores int      `toml:"pinned_cores"`
	CPUs        float64  `toml:"cpus"` // shared logical CPUs, 0 = default_job_cpus
	Devices     []string `toml:"devices"`
	// Image replaces the runner image for matching jobs (Linux). It must be
	// built FROM the default runner image.
	Image string `toml:"image"`
	// Local keeps matching jobs on this host, never on a [[linux.host]]
	// (jobs with devices or pinned cores always stay).
	Local bool `toml:"local"`
	// Machine runs matching jobs only on this machine, waiting for it when
	// it is busy: a [[linux.host]], [[macos.host]], [[windows.vm]] or
	// [[windows.host]] name, or "local" for this host.
	Machine string `toml:"machine"`
	// MaxConcurrent caps how many matching jobs have a runner at once, on
	// every machine together; 0 = no cap. Extra matching jobs wait in the
	// queue, so a pinned rule cannot take every slot of its machine.
	MaxConcurrent int `toml:"max_concurrent"`
}

// Target is an org or repo that runners serve.
type Target struct {
	Org         string   `toml:"org"`
	Repo        string   `toml:"repo"` // owner/name
	RunnerGroup string   `toml:"runner_group"`
	OS          []string `toml:"os"`
	Weight      int      `toml:"weight"`
	Max         int      `toml:"max"`
}

// Core converts a config target into a core.Target.
func (t Target) Core() core.Target {
	if t.Org != "" {
		return core.Target{Owner: t.Org, RunnerGroup: t.RunnerGroup}
	}
	owner, repo, _ := strings.Cut(t.Repo, "/")
	return core.Target{Owner: owner, Repo: repo}
}

// OSes returns the target's operating systems (default linux).
func (t Target) OSes() []core.OS {
	if len(t.OS) == 0 {
		return []core.OS{core.Linux}
	}
	out := make([]core.OS, len(t.OS))
	for i, s := range t.OS {
		out[i] = core.OS(s)
	}
	return out
}

// Default paths.
const (
	EtcDir   = "/etc/runner-warden"
	StateDir = "/var/lib/runner-warden"
	CacheDir = "/var/cache/runner-warden"
	RunDir   = "/run/runner-warden"
)

// Path returns the default config path for an instance.
func Path(instance string) string { return filepath.Join(EtcDir, instance, "config.toml") }

// SocketPath is the control socket of an instance.
func SocketPath(instance string) string { return filepath.Join(RunDir, instance+".sock") }

// Load reads, defaults and validates a config file.
func Load(file string) (*Config, error) {
	var c Config
	md, err := toml.DecodeFile(file, &c)
	if err != nil {
		return nil, err
	}
	if und := md.Undecoded(); len(und) > 0 {
		return nil, fmt.Errorf("unknown config keys: %v", und)
	}
	c.ApplyDefaults()
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

// Save writes the config atomically with 0640 permissions.
func (c *Config) Save(file string) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
		return err
	}
	tmp := file + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o640) //nolint:gosec // group-readable on purpose so the service group can read the config
	if err != nil {
		return err
	}
	if err := toml.NewEncoder(f).Encode(c); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

// ApplyDefaults fills every unset field. Prefix has no default.
func (c *Config) ApplyDefaults() {
	if c.SchemaVersion == 0 {
		c.SchemaVersion = SchemaVersion
	}
	if c.Instance == "" {
		c.Instance = c.Prefix
	}
	def := func(s *string, v string) {
		if *s == "" {
			*s = v
		}
	}
	defSize := func(s *Size, v int64) {
		if *s == 0 {
			*s = Size(v)
		}
	}
	defDur := func(d *Duration, v time.Duration) {
		if *d == 0 {
			*d = Duration(v)
		}
	}
	def(&c.StateDir, filepath.Join(StateDir, c.Instance))
	def(&c.CacheDir, filepath.Join(CacheDir, c.Instance))
	def(&c.LogLevel, "info")
	def(&c.GitHub.TokenFile, filepath.Join(EtcDir, c.Instance, "token"))

	defSize(&c.Limits.DefaultJobMem, 2*units.GiB)
	defSize(&c.Limits.LightThreshold, 1*units.GiB)
	defSize(&c.Limits.RunnerOverhead, 300*units.MiB)
	defSize(&c.Limits.SwapMax, 2*units.GiB)
	defDur(&c.Limits.HoldMax, 30*time.Minute)
	defDur(&c.Limits.ReserveAfter, 5*time.Minute)
	defDur(&c.Limits.HolGrace, 2*time.Minute)
	if c.Limits.Lanes == 0 {
		c.Limits.Lanes = 4
	}
	if c.Limits.MaxParked == 0 {
		c.Limits.MaxParked = 4
	}
	defDur(&c.Limits.AdmissionTimeout, 40*time.Minute)
	if c.Limits.DefaultJobCPUs == 0 {
		c.Limits.DefaultJobCPUs = 2
	}
	if c.Limits.CPUOvercommit == 0 {
		c.Limits.CPUOvercommit = 1
	}

	def(&c.Linux.Image, "ghcr.io/kylepantall/runner-warden-runner:latest")
	def(&c.Linux.DockerSocket, "/var/run/docker.sock")
	if c.Linux.RunnerUID == 0 {
		c.Linux.RunnerUID = 1001
	}
	if c.Linux.OOMScoreAdj == 0 {
		c.Linux.OOMScoreAdj = 500
	}

	def(&c.Windows.Image, "dockurr/windows")
	def(&c.Windows.SSHUser, "runner")
	def(&c.Windows.SSHKeyFile, filepath.Join(c.StateDir, "windows", "id_ed25519"))
	def(&c.Linux.SSHKeyFile, c.Windows.SSHKeyFile)
	def(&c.MacOS.SSHKeyFile, c.Windows.SSHKeyFile)
	for i := range c.MacOS.Hosts {
		h := &c.MacOS.Hosts[i]
		def(&h.Tart, "/opt/homebrew/bin/tart")
		if h.GuestUID == 0 {
			h.GuestUID = 501
		}
	}
	for i := range c.Linux.Hosts {
		h := &c.Linux.Hosts[i]
		def(&h.SSHUser, "root")
		def(&h.Exec, "sudo -n")
		def(&h.Binary, "/usr/local/bin/runner-warden")
		if h.MaxConcurrent == 0 {
			h.MaxConcurrent = 2
		}
	}
	def(&c.Windows.RunnerDir, `C:\actions-runner`)
	def(&c.Windows.WorkDir, `C:\rw`)
	defDur(&c.Windows.IdleTTL, 15*time.Minute)
	for i := range c.Windows.VMs {
		v := &c.Windows.VMs[i]
		def(&v.StorageDir, filepath.Join(c.StateDir, "windows", v.Name, "storage"))
		def(&v.OEMDir, filepath.Join(c.StateDir, "windows", v.Name, "oem"))
		defSize(&v.Mem, 8*units.GiB)
		if v.CPUs == 0 {
			v.CPUs = 4
		}
		def(&v.DiskSize, "96G")
		def(&v.Version, "11")
		if v.SSHPort == 0 {
			v.SSHPort = 2222 + i
		}
	}

	defDur(&c.Hang.Idle, 30*time.Minute)
	defDur(&c.Hang.MaxDuration, 6*time.Hour)
	defDur(&c.Hang.NeverJob, 10*time.Minute)
	defDur(&c.Hang.Grace, 3*time.Minute)

	defDur(&c.Stale.Interval, 2*time.Minute)

	def(&c.AutoCache.Scope, "repo")
	defSize(&c.AutoCache.MaxSize, 50*units.GiB)
	if c.ImageGC.HighWatermark == 0 {
		c.ImageGC.HighWatermark = 85
	}
	defDur(&c.ImageGC.Interval, 20*time.Hour)
	defDur(&c.ImageGC.UnusedFor, 24*time.Hour)

	for i := range c.Caches {
		if c.Caches[i].Mode == "" {
			c.Caches[i].Mode = "shared"
		}
		if c.Caches[i].ContainerPath == "" {
			c.Caches[i].ContainerPath = c.Caches[i].HostPath
		}
		if c.Caches[i].UID == 0 {
			c.Caches[i].UID = c.Linux.RunnerUID
			c.Caches[i].GID = c.Linux.RunnerUID
		}
		def(&c.Caches[i].DirMode, "2775")
	}
	for i := range c.Targets {
		if c.Targets[i].Weight == 0 {
			c.Targets[i].Weight = 1
		}
	}
}

// Validate reports every problem found, joined.
func (c *Config) Validate() error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	if c.SchemaVersion > SchemaVersion {
		add("schema_version %d is newer than this binary (%d)", c.SchemaVersion, SchemaVersion)
	}
	if err := naming.ValidatePrefix(c.Prefix); err != nil {
		add("prefix: %w", err)
	}
	if c.Instance != "" && !regexpSafe(c.Instance) {
		add("instance %q: use lowercase letters, digits and hyphens", c.Instance)
	}
	for _, p := range c.Linux.AllowedBinds {
		if !strings.HasPrefix(p, "/") || path.Clean(p) == "/" {
			add("linux.allowed_binds %q: use an absolute path other than /", p)
		}
	}
	for _, p := range c.Linux.AllowedImages {
		if p == "" {
			add("linux.allowed_images: empty pattern")
		} else if _, err := path.Match(p, ""); err != nil {
			add("linux.allowed_images %q: %v", p, err)
		}
	}
	for _, p := range c.Linux.PersistentNames {
		if p == "" {
			add("linux.persistent_names: empty pattern")
		} else if _, err := path.Match(p, ""); err != nil {
			add("linux.persistent_names %q: %v", p, err)
		}
	}
	if c.Limits.Lanes < 0 || c.Limits.MaxParked < 0 {
		add("limits.lanes and limits.max_parked must not be negative")
	}
	if c.Limits.MemoryBudget <= 0 {
		add("limits.memory_budget is required")
	}
	if c.Windows.Enabled && len(c.Windows.VMs) > 0 && c.Windows.MaxConcurrent < 1 {
		add("windows.max_concurrent is required when windows is enabled (number of Windows licences)")
	}
	if c.Windows.Enabled && len(c.Windows.VMs) == 0 && len(c.Windows.Hosts) == 0 {
		add("windows: define at least one [[windows.vm]] or [[windows.host]]")
	}
	vmNames, vmPorts := map[string]bool{}, map[int]bool{}
	for i, v := range c.Windows.VMs {
		if naming.ValidatePrefix(v.Name) != nil {
			add("windows.vm[%d]: name must be lowercase letters, digits and hyphens", i)
		}
		if vmNames[v.Name] || vmPorts[v.SSHPort] {
			add("windows.vm %q: duplicate name or ssh_port", v.Name)
		}
		vmNames[v.Name], vmPorts[v.SSHPort] = true, true
		if len(v.Targets) == 0 {
			add("windows.vm %q: set targets (owners or owner/repo; [\"*\"] for any): jobs share this persistent VM", v.Name)
		}
	}
	for i, h := range c.Windows.Hosts {
		if naming.ValidatePrefix(h.Name) != nil {
			add("windows.host[%d]: name must be lowercase letters, digits and hyphens", i)
		}
		if vmNames[h.Name] {
			add("windows.host %q: name already used by a vm or host", h.Name)
		}
		vmNames[h.Name] = true
		if h.Address == "" || strings.ContainsAny(h.Address, " /@") {
			add("windows.host %q: address must be a host or host:port", h.Name)
		}
		if len(h.Targets) == 0 {
			add("windows.host %q: set targets (owners or owner/repo; [\"*\"] for any)", h.Name)
		}
		if h.MaxConcurrent < 0 || h.MaxConcurrent > 16 {
			add("windows.host %q: max_concurrent must be 1-16", h.Name)
		}
		if h.TaskLogon != "" && h.TaskLogon != "Interactive" && h.TaskLogon != "S4U" {
			add("windows.host %q: task_logon must be Interactive or S4U", h.Name)
		}
	}
	for i, h := range c.Linux.Hosts {
		if naming.ValidatePrefix(h.Name) != nil {
			add("linux.host[%d]: name must be lowercase letters, digits and hyphens", i)
		}
		if vmNames[h.Name] {
			add("linux.host %q: name already used by another host or vm", h.Name)
		}
		vmNames[h.Name] = true
		if !c.Linux.Enabled {
			add("linux.host %q: [linux] must be enabled", h.Name)
		}
		if h.Address == "" || strings.ContainsAny(h.Address, " /@") {
			add("linux.host %q: address must be a host or host:port", h.Name)
		}
		if len(h.Targets) == 0 {
			add("linux.host %q: set targets (owners or owner/repo; [\"*\"] for any)", h.Name)
		}
		if h.MaxConcurrent < 0 {
			add("linux.host %q: max_concurrent must not be negative", h.Name)
		}
		if !strings.HasPrefix(h.Binary, "/") || strings.ContainsAny(h.Binary, " '\"$`\\") {
			add("linux.host %q: binary must be an absolute path without spaces or quotes", h.Name)
		}
	}
	if s := c.AutoCache.Scope; s != "repo" && s != "org" && s != "off" {
		add("auto_cache.scope must be repo, org or off")
	}
	aptRe := regexp.MustCompile(`^[a-z0-9][a-z0-9+.\-]*(=[A-Za-z0-9.+:~\-]+)?$`)
	builds := map[string]bool{}
	for i, b := range c.Linux.Builds {
		if naming.ValidatePrefix(b.Name) != nil || builds[b.Name] {
			add("linux.build[%d]: name must be unique lowercase letters, digits and hyphens", i)
		}
		builds[b.Name] = true
		if len(b.Packages) == 0 {
			add("linux.build %q: list its packages", b.Name)
		}
		for _, p := range b.Packages {
			if !aptRe.MatchString(p) {
				add("linux.build %q: %q is not an apt package name", b.Name, p)
			}
		}
	}
	for i, p := range c.Windows.Packages {
		if !shellSafe(p.ID) {
			add("windows.package[%d]: id must be a winget package id", i)
		}
		if strings.ContainsAny(p.Override, "'`\n") {
			add("windows.package %q: override must not contain quotes or newlines", p.ID)
		}
	}
	for i, h := range c.MacOS.Hosts {
		if naming.ValidatePrefix(h.Name) != nil {
			add("macos.host[%d]: name must be lowercase letters, digits and hyphens", i)
		}
		if vmNames[h.Name] {
			add("macos.host %q: name already used by another host or vm", h.Name)
		}
		vmNames[h.Name] = true
		if h.Address == "" || strings.ContainsAny(h.Address, " /@") {
			add("macos.host %q: address must be a host or host:port", h.Name)
		}
		if h.SSHUser == "" || !shellSafe(h.SSHUser) {
			add("macos.host %q: ssh_user is required", h.Name)
		}
		if !shellSafe(h.VM) {
			add("macos.host %q: vm must be a tart VM name (letters, digits, - _ .)", h.Name)
		}
		if !strings.HasPrefix(h.Tart, "/") || strings.ContainsAny(h.Tart, " '\"$`\\") {
			add("macos.host %q: tart must be an absolute path without spaces or quotes", h.Name)
		}
		if len(h.Targets) == 0 {
			add("macos.host %q: set targets (owners or owner/repo; [\"*\"] for any)", h.Name)
		}
	}
	if c.MacOS.Enabled && len(c.MacOS.Hosts) == 0 {
		add("macos: define at least one [[macos.host]]")
	}
	if !c.Linux.Enabled && !c.Windows.Enabled && !c.MacOS.Enabled {
		add("enable at least one of [linux], [windows] or [macos]")
	}
	for i, ca := range c.Caches {
		if ca.Name == "" || ca.HostPath == "" {
			add("cache[%d]: name and host_path are required", i)
		}
		if ca.Mode != "shared" && ca.Mode != "pooled" {
			add("cache %q: mode must be shared or pooled", ca.Name)
		}
		if !filepath.IsAbs(ca.HostPath) || !filepath.IsAbs(ca.ContainerPath) {
			add("cache %q: paths must be absolute", ca.Name)
		}
	}
	for i, co := range c.Costs {
		if strings.Count(co.Match, "/") != 3 {
			add("cost[%d]: match must be owner/repo/workflow/job, got %q", i, co.Match)
		} else if _, err := path.Match(co.Match, ""); err != nil {
			add("cost[%d]: bad pattern %q: %w", i, co.Match, err)
		}
		if co.Mem <= 0 && !co.Local && co.Machine == "" {
			add("cost[%d]: mem is required", i)
		}
		if co.Machine != "" && co.Machine != "local" && !vmNames[co.Machine] {
			add("cost[%d]: machine %q is not a configured host or vm (or \"local\")", i, co.Machine)
		}
		if co.CPUs < 0 {
			add("cost[%d]: cpus must not be negative", i)
		}
		if co.MaxConcurrent < 0 {
			add("cost[%d]: max_concurrent must not be negative", i)
		}
	}
	if c.Limits.DefaultJobCPUs < 0 {
		add("limits.default_job_cpus must not be negative")
	}
	if c.Limits.CPUOvercommit < 1 || c.Limits.CPUOvercommit > 4 {
		add("limits.cpu_overcommit must be between 1 and 4")
	}
	seen := map[string]bool{}
	for i, t := range c.Targets {
		switch {
		case (t.Org == "") == (t.Repo == ""):
			add("target[%d]: set exactly one of org or repo", i)
		case t.Repo != "" && strings.Count(t.Repo, "/") != 1:
			add("target[%d]: repo must be owner/name", i)
		case t.Repo != "" && t.RunnerGroup != "":
			add("target[%d]: runner_group only applies to org targets", i)
		}
		for _, o := range t.OSes() {
			if o != core.Linux && o != core.Windows && o != core.MacOS {
				add("target[%d]: unsupported os %q", i, o)
			}
			if o == core.MacOS && !c.MacOS.Enabled {
				add("target[%d]: macos requested but [macos] is not enabled", i)
			}
			if o == core.Windows && !c.Windows.Enabled {
				add("target[%d]: windows requested but [windows] is not enabled", i)
			}
			if o == core.Linux && !c.Linux.Enabled {
				add("target[%d]: linux requested but [linux] is not enabled", i)
			}
		}
		k := t.Org + t.Repo
		if seen[k] {
			add("target %q listed twice", k)
		}
		seen[k] = true
	}
	return errors.Join(errs...)
}

func regexpSafe(s string) bool { return naming.ValidatePrefix(s) == nil }

// shellSafe reports a non-empty name of letters, digits and - _ . only.
func shellSafe(s string) bool {
	if s == "" {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' && r != '.'
	})
}
