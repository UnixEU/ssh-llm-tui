package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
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
var version = "1.4.5"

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
	gpus := gpuinfo.NewPoller(cfg.GPU.Mode, cfg.GPU.SMIPath, cfg.GPU.Interval.Duration())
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
	// A session starts on the default backend. Choosing another one comes
	// with the backend picker.
	home := reg.Default()
	srv, err := sshserver.NewWith(cfg.Server, func(sess ssh.Session) (tea.Model, []tea.ProgramOption) {
		model := ui.New(ui.Options{
			Config:      cfg,
			Backend:     home.Backend,
			BackendName: home.Name,
			Gate:        home.Gate,
			Files:       files,
			Downloads:   dl,
			Edits:       workspaces,
			GPU:         gpus,
			Sys:         sys,
			Unloader:    home.Tracker,
			Budget:      cfg.Uploads.TokenBudget,
			Resolver:    home.Resolver,
			Learned:     home.Learned,
			ReadRAM:     sysmem.Read,
			Hub:         home.Hub,
			Pulls:       home.Pulls,
			Renderer:    bubbletea.MakeRenderer(sess),
			User:        sess.User(),
			Version:     version,
			Session:     sess.Context(),
		})
		return model, []tea.ProgramOption{
			tea.WithAltScreen(),
			tea.WithoutSignalHandler(),
		}
	}, home.Tracker, sshserver.Stores{Uploads: files, Downloads: dl, Extra: []sshserver.UserSessions{workspaces}})
	if err != nil {
		return err
	}

	logger.Printf("version %s listening on %s auth=%s backend=%s", version, cfg.Server.Addr(), cfg.Server.AuthMode, home.Name)
	if cfg.Server.AuthMode == "open" {
		logger.Printf("warning: AUTH_MODE=open accepts every connection. Use it on a trusted LAN only.")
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
	if d, ok := backend.Unwrap(e.Backend).(interface{ Describe() string }); ok {
		label += " [" + d.Describe() + "]"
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
