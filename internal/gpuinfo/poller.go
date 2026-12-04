package gpuinfo

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// source reads every GPU of one kind from one place.
type source interface {
	// name is what the snapshot reports as Source, and what Detail says
	// was tried.
	name() string
	vendor() string
	query(ctx context.Context) ([]GPU, error)
}

// errNotFound means the tool or the files for a source are not there. It is
// the normal answer for the sources a host does not use.
var errNotFound = errors.New("not found")

// Options configures a Poller.
type Options struct {
	// Mode is "auto" or "off".
	Mode     string
	Interval time.Duration
	// NvidiaSMI, AMDSMI and ROCmSMI are the tool paths. Empty means the
	// tool's own name, looked up in PATH.
	NvidiaSMI string
	AMDSMI    string
	ROCmSMI   string
	// SysfsRoot is the sysfs mount, "/sys" when empty. Tests point it at
	// a fake tree.
	SysfsRoot string
	// AMDUnified decides whether an AMD GPU's GTT pool counts as GPU
	// memory: "auto" (an APU counts VRAM + GTT, a discrete card VRAM only),
	// "on" (every AMD GPU counts both) or "off" (VRAM only).
	AMDUnified string
	// Logf receives one line when the source changes. Optional.
	Logf func(format string, args ...any)
}

// Poller samples the GPUs on an interval.
type Poller struct {
	mode     string
	interval time.Duration
	sources  []source
	logf     func(string, ...any)
	mu       sync.RWMutex
	snap     Snapshot
	lastLog  string
}

// NewPoller builds an NVIDIA-first poller with the default AMD sources.
// mode is "auto" or "off". It keeps the original signature; New takes the
// full set of options.
func NewPoller(mode, bin string, interval time.Duration) *Poller {
	return New(Options{Mode: mode, NvidiaSMI: bin, Interval: interval})
}

// New builds a poller. Sources are tried in this order and the first that
// returns GPUs wins: nvidia-smi, amd-smi, rocm-smi, amdgpu sysfs.
func New(o Options) *Poller {
	if o.Interval <= 0 {
		o.Interval = 2 * time.Second
	}
	mode := strings.ToLower(strings.TrimSpace(o.Mode))
	if mode == "" {
		mode = "auto"
	}
	unified := strings.ToLower(strings.TrimSpace(o.AMDUnified))
	switch unified {
	case "on", "off":
	default:
		unified = "auto"
	}
	p := &Poller{mode: mode, interval: o.Interval, logf: o.Logf}
	p.sources = []source{
		&nvidiaSource{bin: pick(o.NvidiaSMI, "nvidia-smi")},
		&amdSMISource{bin: pick(o.AMDSMI, "amd-smi"), unified: unified},
		&rocmSMISource{bin: pick(o.ROCmSMI, "rocm-smi"), unified: unified},
		&sysfsSource{root: pick(o.SysfsRoot, "/sys"), unified: unified},
	}
	if mode == "off" {
		p.snap = Snapshot{Disabled: true, Message: "GPU stats off"}
	}
	return p
}

func pick(v, def string) string {
	if v = strings.TrimSpace(v); v != "" {
		return v
	}
	return def
}

// Start samples until ctx is cancelled. The first sample runs immediately.
func (p *Poller) Start(ctx context.Context) {
	if p == nil || p.mode == "off" {
		return
	}
	p.sample(ctx)
	t := time.NewTicker(p.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			p.sample(ctx)
		}
	}
}

func (p *Poller) sample(ctx context.Context) {
	snap := p.query(ctx)
	p.mu.Lock()
	p.snap = snap
	p.mu.Unlock()
	p.report(snap)
}

// report logs when the working source appears, changes or disappears, so a
// host that silently has no GPU memory source is visible in the logs.
func (p *Poller) report(s Snapshot) {
	if p.logf == nil {
		return
	}
	line := ""
	if s.OK {
		line = fmt.Sprintf("GPU stats: %d %s GPU(s) from %s", len(s.GPUs), s.Vendor, s.Source)
	} else {
		line = "GPU stats: " + s.Detail
	}
	if line == p.lastLog {
		return
	}
	p.lastLog = line
	p.logf("%s", line)
}

func (p *Poller) query(ctx context.Context) Snapshot {
	var tried []string
	for _, src := range p.sources {
		gpus, err := src.query(ctx)
		if err == nil && len(gpus) > 0 {
			for i := range gpus {
				gpus[i].Vendor = src.vendor()
			}
			return Snapshot{OK: true, Vendor: src.vendor(), Source: src.name(), GPUs: gpus, At: time.Now()}
		}
		if err == nil {
			err = errNotFound
		}
		tried = append(tried, src.name()+": "+briefErr(err))
	}
	return Snapshot{
		OK:      false,
		Message: "GPU n/a",
		Detail:  "no GPU memory source found: install amd-smi or rocm-smi, or make /sys readable (" + strings.Join(tried, "; ") + ")",
		At:      time.Now(),
	}
}

func briefErr(err error) string {
	if errors.Is(err, errNotFound) {
		return "not found"
	}
	s := strings.Join(strings.Fields(err.Error()), " ")
	if len(s) > 80 {
		s = s[:80] + "…"
	}
	return s
}

// runTool runs a GPU tool and returns its stdout. A missing binary gives
// errNotFound.
func runTool(ctx context.Context, timeout time.Duration, bin string, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := exec.CommandContext(cctx, bin, args...).Output()
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return "", errNotFound
		}
		if cctx.Err() != nil {
			return "", fmt.Errorf("%s timed out", bin)
		}
		return "", fmt.Errorf("%s failed: %w", bin, err)
	}
	return string(out), nil
}

// Refresh samples now and returns the result, so a fit check does not act
// on a reading that is a poll interval old.
func (p *Poller) Refresh(ctx context.Context) Snapshot {
	if p == nil || p.mode == "off" {
		return p.Snapshot()
	}
	p.sample(ctx)
	return p.Snapshot()
}

// SetSnapshot replaces the latest sample. Tests use it to draw a panel
// without running a GPU tool.
func (p *Poller) SetSnapshot(s Snapshot) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.snap = s
	p.mu.Unlock()
}

// Snapshot returns the latest sample.
func (p *Poller) Snapshot() Snapshot {
	if p == nil {
		return Snapshot{Disabled: true}
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.snap
}
