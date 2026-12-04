package ui

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
	"github.com/UnixEU/ssh-llm-tui/internal/backend/dmr"
	"github.com/UnixEU/ssh-llm-tui/internal/fit"
	"github.com/UnixEU/ssh-llm-tui/internal/hub"
	"github.com/UnixEU/ssh-llm-tui/internal/pull"
	tea "github.com/charmbracelet/bubbletea"
)

// capsModel is a session on a fake backend that offers only caps.
func capsModel(t *testing.T, caps backend.Caps) (*Model, *fakeBackend) {
	t.Helper()
	m := testModel(t)
	fb := newFakeBackend(caps)
	m.backend = fb
	return m, fb
}

// run executes a command and returns its message. Batches are not expected.
func runCmd(t *testing.T, cmd tea.Cmd) tea.Msg {
	t.Helper()
	if cmd == nil {
		return nil
	}
	return cmd()
}

func TestDMRCapsAreEverything(t *testing.T) {
	want := []backend.Caps{
		backend.CapChat, backend.CapListModels, backend.CapLoad, backend.CapUnload,
		backend.CapConfigure, backend.CapReadCtx, backend.CapRunning, backend.CapPull,
	}
	for _, c := range want {
		if !dmr.Caps.Has(c) {
			t.Fatalf("dmr lacks %v", c)
		}
	}
}

func TestPullScreenNeedsPullCap(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, tc := range []struct {
		caps backend.Caps
		want bool
	}{
		{dmr.Caps, true},
		{dmr.Caps &^ backend.CapPull, false},
	} {
		m, fb := capsModel(t, tc.caps)
		m.hubc = hub.New(hub.Options{})
		m.pulls = pull.New(ctx, fb, 1)
		if got := m.hubReady(); got != tc.want {
			t.Fatalf("caps %v: hubReady %v, want %v", tc.caps, got, tc.want)
		}
	}
}

func TestSetupFlowNeedsConfigureCap(t *testing.T) {
	m, _ := capsModel(t, dmr.Caps)
	if !m.configures() {
		t.Fatal("dmr caps should keep the setup flow")
	}
	m.screen, m.modelID = screenChat, "docker.io/ai/example:8b"
	if !slices.Contains(m.helpLabels(false), "ctrl+o options") {
		t.Fatal("ctrl+o missing with CapConfigure")
	}

	m, fb := capsModel(t, dmr.Caps&^backend.CapConfigure)
	if m.configures() {
		t.Fatal("setup flow offered without CapConfigure")
	}
	m.screen, m.modelID = screenChat, "docker.io/ai/example:8b"
	if slices.Contains(m.helpLabels(false), "ctrl+o options") {
		t.Fatal("ctrl+o offered without CapConfigure")
	}
	m.onKey(tea.KeyMsg{Type: tea.KeyCtrlO})
	if m.screen != screenChat {
		t.Fatalf("ctrl+o left the chat: screen %v", m.screen)
	}
	if calls := fb.called(); len(calls) != 0 {
		t.Fatalf("backend touched: %v", calls)
	}
}

func TestWarmSkippedWithoutLoadCap(t *testing.T) {
	m, fb := capsModel(t, 0)
	_, cmd := m.startWarm("model-a")
	msg, ok := runCmd(t, cmd).(warmMsg)
	if !ok || msg.err != nil || msg.model != "model-a" {
		t.Fatalf("msg %+v", msg)
	}
	if calls := fb.called(); len(calls) != 0 {
		t.Fatalf("warm without CapLoad called %v", calls)
	}
	m.Update(msg)
	if m.screen != screenChat || m.modelID != "model-a" {
		t.Fatalf("screen %v model %q", m.screen, m.modelID)
	}

	m, fb = capsModel(t, backend.CapLoad)
	_, cmd = m.startWarm("model-a")
	if msg := runCmd(t, cmd).(warmMsg); msg.err == nil {
		t.Fatal("fake warm should fail")
	}
	if !slices.Contains(fb.called(), "warm") {
		t.Fatalf("calls %v", fb.called())
	}
}

func TestChangeModelWithoutUnloadCapReturnsToList(t *testing.T) {
	m, fb := capsModel(t, 0)
	m.screen, m.modelID = screenChat, "model-a"
	_, cmd := m.changeModel()
	if m.screen != screenModels || m.modelID != "" {
		t.Fatalf("screen %v model %q", m.screen, m.modelID)
	}
	if _, ok := runCmd(t, cmd).(modelsMsg); !ok {
		t.Fatal("expected a model list refresh")
	}
	if slices.Contains(fb.called(), "unload") {
		t.Fatal("unload called without CapUnload")
	}

	m, fb = capsModel(t, backend.CapUnload)
	m.screen, m.modelID = screenChat, "model-a"
	_, cmd = m.changeModel()
	if m.screen != screenLoading {
		t.Fatalf("screen %v", m.screen)
	}
	if _, ok := runCmd(t, cmd).(unloadMsg); !ok || !slices.Contains(fb.called(), "unload") {
		t.Fatalf("calls %v", fb.called())
	}
}

func TestContextSizeNeedsReadCtxCap(t *testing.T) {
	m, _ := capsModel(t, 0)
	if cmd := m.fetchCtxSize("model-a"); cmd != nil {
		t.Fatal("fetchCtxSize without CapReadCtx")
	}
	m, fb := capsModel(t, backend.CapReadCtx)
	if cmd := m.fetchCtxSize("model-a"); cmd == nil {
		t.Fatal("no fetch with CapReadCtx")
	} else {
		cmd()
	}
	if !slices.Contains(fb.called(), "configs") {
		t.Fatalf("calls %v", fb.called())
	}
}

func TestProbeAsksOnlyForOfferedState(t *testing.T) {
	m, fb := capsModel(t, backend.CapConfigure)
	_, cmd := m.startProbe("model-a", false)
	runCmd(t, cmd)
	if calls := fb.called(); len(calls) != 0 {
		t.Fatalf("probe without CapRunning or CapReadCtx called %v", calls)
	}

	m, fb = capsModel(t, backend.CapConfigure|backend.CapRunning|backend.CapReadCtx)
	_, cmd = m.startProbe("model-a", false)
	runCmd(t, cmd)
	calls := fb.called()
	if !slices.Contains(calls, "running") || !slices.Contains(calls, "configs") {
		t.Fatalf("calls %v", calls)
	}
}

func TestApplyUsesOnlyOfferedCaps(t *testing.T) {
	m, fb := capsModel(t, backend.CapConfigure)
	m.fit = &fitState{model: "model-a"}
	_, cmd := m.applyFit()
	runCmd(t, cmd)
	calls := fb.called()
	if !slices.Contains(calls, "configure") {
		t.Fatalf("calls %v", calls)
	}
	if slices.Contains(calls, "warm") {
		t.Fatal("warm without CapLoad")
	}
}

func TestFitScreenHidesUnloadAndCommandWithoutCaps(t *testing.T) {
	for _, tc := range []struct {
		caps       backend.Caps
		unload, as bool
	}{
		{dmr.Caps, true, true},
		{dmr.Caps &^ (backend.CapUnload | backend.CapConfigure), false, false},
	} {
		fb := newFakeBackend(tc.caps)
		m := fitModel(t, nil, fb)
		probe(m, denseModel(), nil, 8)
		m.fit.ctxIdx = 2
		m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		if m.screen != screenFit || m.fit.result.Verdict != fit.NoFit {
			t.Fatalf("screen %v verdict %v", m.screen, m.fit.result.Verdict)
		}
		m.fit.loaded = true
		view := m.View()
		if got := strings.Contains(view, "unload idle models"); got != tc.unload {
			t.Fatalf("caps %v: unload hint %v", tc.caps, got)
		}
		if got := strings.Contains(view, "docker model configure"); got != tc.as {
			t.Fatalf("caps %v: command footer %v", tc.caps, got)
		}
		_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("u")})
		if cmd != nil {
			done := make(chan struct{})
			go func() { cmd(); close(done) }()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("unload command hung")
			}
		}
		if got := slices.Contains(fb.called(), "unload"); got != tc.unload {
			t.Fatalf("caps %v: u unloaded %v (calls %v)", tc.caps, got, fb.called())
		}
	}
}

func TestNoBackendReportsIt(t *testing.T) {
	m := testModel(t)
	m.backend = nil
	_, cmd := m.startWarm("model-a")
	if msg := runCmd(t, cmd).(warmMsg); msg.err != errNoBackend {
		t.Fatalf("warm err %v", msg.err)
	}
	if m.configures() != m.cfg.ConfiguresDMR() {
		t.Fatal("nil backend changed the setup flow")
	}
	if got := m.displayName(" model-a "); got != "model-a" {
		t.Fatalf("display %q", got)
	}
}
