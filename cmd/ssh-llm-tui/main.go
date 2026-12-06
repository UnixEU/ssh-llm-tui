package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
	"github.com/UnixEU/ssh-llm-tui/internal/config"
	"github.com/UnixEU/ssh-llm-tui/internal/diskspace"
	"github.com/UnixEU/ssh-llm-tui/internal/downloads"
	"github.com/UnixEU/ssh-llm-tui/internal/edits"
	"github.com/UnixEU/ssh-llm-tui/internal/gpuinfo"
	"github.com/UnixEU/ssh-llm-tui/internal/hub"
	"github.com/UnixEU/ssh-llm-tui/internal/modelstore"
	"github.com/UnixEU/ssh-llm-tui/internal/pull"
	"github.com/UnixEU/ssh-llm-tui/internal/registry"
	"github.com/UnixEU/ssh-llm-tui/internal/sshserver"
	"github.com/UnixEU/ssh-llm-tui/internal/sysmem"
	"github.com/UnixEU/ssh-llm-tui/internal/sysstat"
	"github.com/UnixEU/ssh-llm-tui/internal/ui"
	"github.com/UnixEU/ssh-llm-tui/internal/uploads"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/ssh"
	"github.com/charmbracelet/wish/bubbletea"
)

// version is the release. The Docker build may override it with -X.
var version = "1.5.1"

const defaultConfigPath = "/config/config.yaml"

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "-version" || os.Args[1] == "--version") {
		fmt.Println("ssh-llm-tui", version)
		return
	}
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	logger := log.New(os.Stderr, "ssh-llm-tui: ", log.LstdFlags|log.Lmsgprefix)
	cfg, err := loadConfig()
	if err != nil {
		return err
	}

	for _, w := range cfg.Warnings {
		logger.Printf("warning: %s", w)
	}

	files := uploads.New(cfg.Uploads.Dir, cfg.Uploads.MaxBytes, cfg.Uploads.MaxFiles)
	files.SetImageLimits(cfg.Uploads.ImageMaxPx, int(cfg.Uploads.ImageMaxBytes))
	files.SetMaxTotalBytes(cfg.Uploads.MaxTotalBytes)
	files.SetIgnore(uploads.ParseIgnore(cfg.Uploads.Ignore))
	files.SetAutoInclude(cfg.Uploads.TokenBudget, cfg.Uploads.AutoInclude)
	if err := os.MkdirAll(cfg.Uploads.Dir, 0o700); err != nil {
		logger.Printf("warning: upload dir %s: %v (files stay in memory)", cfg.Uploads.Dir, err)
	}
	dl := downloads.New(cfg.Downloads.Dir, cfg.Downloads.MaxTotalBytes)
	if _, err := os.Stat(cfg.Downloads.Dir); err != nil {
		logger.Printf("warning: download dir %s: %v (exports will fail)", cfg.Downloads.Dir, err)
	}
	checkSpace(logger, []diskspace.Check{
		{Name: "UPLOAD_MAX_TOTAL_BYTES", Dir: cfg.Uploads.Dir, Limit: cfg.Uploads.MaxTotalBytes},
		{Name: "DOWNLOAD_MAX_TOTAL_BYTES", Dir: cfg.Downloads.Dir, Limit: cfg.Downloads.MaxTotalBytes},
	})
	workspaces := edits.NewManager()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	gpus := gpuinfo.New(gpuinfo.Options{
		Mode:       cfg.GPU.Mode,
		Interval:   cfg.GPU.Interval.Duration(),
		NvidiaSMI:  cfg.GPU.SMIPath,
		AMDSMI:     cfg.GPU.AMDSMIPath,
		ROCmSMI:    cfg.GPU.ROCmSMIPath,
		AMDUnified: cfg.GPU.AMDUnified,
		Logf:       logger.Printf,
	})
	go gpus.Start(ctx)
	var sys *sysstat.Poller
	if cfg.SysStatsOn() {
		sys = sysstat.NewPoller(cfg.GPU.Interval.Duration())
		go sys.Start(ctx)
	}
	store := openStore(logger, cfg)
	var hubClient *hub.Client
	if cfg.PullOn() {
		hubClient = hub.New(hub.Options{
			BaseURL:   cfg.Hub.URL,
			Namespace: cfg.Hub.Namespace,
			TTL:       cfg.Hub.CacheTTL.Duration(),
			AllTags:   cfg.Hub.AllTags == "on",
		})
	}
	reg, err := registry.New(ctx, cfg, registry.Options{Store: store, Hub: hubClient, Log: logger})
	if err != nil {
		return err
	}
	for _, e := range reg.All() {
		probeBackend(logger, e)
		if e.Pulls != nil {
			name := e.Name
			multi := reg.Len() > 1
			e.Pulls.OnFinish(func(j pull.Job) {
				where := ""
				if multi {
					where = " on " + name
				}
				if j.Err != "" {
					logger.Printf("pull %s%s by %s: %s: %s", j.Ref, where, j.User, j.State, j.Err)
					return
				}
				logger.Printf("pull %s%s by %s: %s", j.Ref, where, j.User, j.State)
			})
		}
	}
	if cfg.PullOn() && cfg.ModelsDir() == "" {
		logger.Printf("MODEL_STORE_PATH is not set; model pulls cannot check free space on the model disk")
	}
	// A session starts on the default backend; b switches it. The binding
	// opens before the TUI handler runs and closes after it returns, so
	// each backend counts its own sessions.
	home := reg.Default()
	bindings := newBindings(reg)
	slots := make(map[string]chan struct{})
	for name, account := range cfg.Server.Accounts {
		if account.MaxGenerations > 0 {
			slots[name] = make(chan struct{}, account.MaxGenerations)
		}
	}
	srv, err := sshserver.NewWith(cfg.Server, func(sess ssh.Session) (tea.Model, []tea.ProgramOption) {
		var policy *config.Account
		if account, ok := cfg.Server.Accounts[sess.User()]; ok {
			policy = &account
		}
		var acquire func() (func(), bool)
		if limit := slots[sess.User()]; limit != nil {
			acquire = func() (func(), bool) {
				select {
				case limit <- struct{}{}:
					return func() { <-limit }, true
				default:
					return nil, false
				}
			}
		}
		model := ui.New(ui.Options{
			Account:           policy,
			AcquireGeneration: acquire,
			Config:            cfg,
			Sessions:          bindings.get(sess),
			Files:             files,
			Downloads:         dl,
			Edits:             workspaces,
			GPU:               gpus,
			Sys:               sys,
			Budget:            cfg.Uploads.TokenBudget,
			ReadRAM:           sysmem.Read,
			Renderer:          bubbletea.MakeRenderer(sess),
			User:              sess.User(),
			Version:           version,
			Session:           sess.Context(),
		})
		return model, []tea.ProgramOption{
			tea.WithAltScreen(),
			tea.WithoutSignalHandler(),
		}
	}, nil, sshserver.Stores{Uploads: files, Downloads: dl, Extra: []sshserver.UserSessions{workspaces}, Sessions: bindings})
	if err != nil {
		return err
	}

	logger.Printf("version %s listening on %s auth=%s backend=%s", version, cfg.Server.Addr(), cfg.Server.AuthMode, home.Name)
	if cfg.Server.AuthMode == "open" {
		logger.Printf("warning: AUTH_MODE=open accepts every connection. Use it on a trusted LAN only.")
	}
	if cfg.BackendPolicy.CustomOn() {
		logger.Printf("custom backend URLs: %s (%d allow_hosts entries)", cfg.BackendPolicy.Mode, len(cfg.BackendPolicy.Rules))
	}
	if cfg.Server.AuthMode == "open" && cfg.Server.AuthorizedKeysPath != "" {
		logger.Printf("warning: authorized keys file %s is not enforced while AUTH_MODE=open", cfg.Server.AuthorizedKeysPath)
	}

	errCh := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !sshserver.IsClosed(err) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		logger.Printf("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}

// openStore opens the optional read-only model store mount. It is not
// required: without it the check falls back to measured usage and asks
// before loading a model of unknown size.
func openStore(logger *log.Logger, cfg config.Config) *modelstore.Store {
	store, err := modelstore.Open(cfg.Fit.ModelStorePath)
	switch {
	case err != nil:
		logger.Printf("warning: %v; model sizes come from measured usage only", err)
	case store != nil:
		logger.Printf("model store mounted at %s (read-only header reads)", store.Root())
	case cfg.FitOn():
		logger.Printf("MODEL_STORE_PATH is not set; the memory check uses measured usage and asks before loading unknown models")
	}
	return store
}

func loadConfig() (config.Config, error) {
	path := os.Getenv("CONFIG_PATH")
	opts := config.LoadOptions{Getenv: os.Getenv}
	if path != "" {
		opts.Path = path
		opts.RequireFile = true
	} else if _, err := os.Stat(defaultConfigPath); err == nil {
		opts.Path = defaultConfigPath
	}
	cfg, err := config.Load(opts)
	if err != nil {
		return config.Config{}, err
	}
	return cfg, nil
}

// probeBackend logs whether a backend answers. A failure is only a
// warning: the server may start after this one.
func probeBackend(logger *log.Logger, e *registry.Entry) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	label := e.Name + " (" + e.Kind + ") at " + e.URL
	if e.Kind == "dmr" && e.Name == config.LegacyBackendName {
		label = "DMR at " + e.URL
	}
	models, err := e.Backend.ListModels(ctx)
	e.Observe(err, len(models))
	if err != nil {
		var netErr net.Error
		if errors.As(err, &netErr) {
			logger.Printf("warning: %s is not reachable yet: %v", label, err)
			return
		}
		logger.Printf("warning: %s: %v", label, err)
		return
	}
	noun := "available"
	if backend.Has(e.Backend, backend.CapPull) {
		noun = "pulled"
	}
	if d := registry.Describe(e.Backend); d != "" && d != e.Kind {
		label += " [" + d + "]"
	}
	logger.Printf("%s reachable (%d model(s) %s)", label, len(models), noun)
}

// checkSpace warns when a per-user limit is larger than the filesystem
// that holds it (usually a compose tmpfs), since uploads or exports would
// then fail before the limit is reached.
func checkSpace(logger *log.Logger, checks []diskspace.Check) {
	for _, c := range checks {
		info, err := diskspace.Read(c.Dir)
		if err != nil {
			continue
		}
		if diskspace.Short(info, c.Limit) {
			logger.Printf("warning: %s is %s, but %s holds only %s; raise the tmpfs size (UPLOADS_TMPFS_SIZE / DOWNLOADS_TMPFS_SIZE in .env) or lower the limit",
				c.Name, config.FormatBytes(c.Limit), c.Dir, config.FormatBytes(info.TotalBytes))
		}
	}
}

// bindings holds each TUI session's backend binding from open to close.
type bindings struct {
	reg *registry.Registry
	mu  sync.Mutex
	m   map[ssh.Session]*registry.Session
}

func newBindings(reg *registry.Registry) *bindings {
	return &bindings{reg: reg, m: map[ssh.Session]*registry.Session{}}
}

func (b *bindings) Open(sess ssh.Session) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.m[sess] = b.reg.NewSession()
}

func (b *bindings) Close(sess ssh.Session) {
	b.mu.Lock()
	s := b.m[sess]
	delete(b.m, sess)
	b.mu.Unlock()
	if s != nil {
		s.Close()
	}
}

// get returns the session's binding. Open always runs first; the fallback
// only guards against a handler called without it.
func (b *bindings) get(sess ssh.Session) *registry.Session {
	b.mu.Lock()
	defer b.mu.Unlock()
	if s, ok := b.m[sess]; ok {
		return s
	}
	s := b.reg.NewSession()
	b.m[sess] = s
	return s
}
