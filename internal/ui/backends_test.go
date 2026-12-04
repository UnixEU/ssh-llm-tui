package ui

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
	"github.com/UnixEU/ssh-llm-tui/internal/config"
	"github.com/UnixEU/ssh-llm-tui/internal/registry"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// liveBackend lists one model and answers every chat with "hi". failList
// makes the list fail.
type liveBackend struct {
	name     string
	failList atomic.Bool
	mu       sync.Mutex
	calls    []string
}

func (b *liveBackend) record(c string) {
	b.mu.Lock()
	b.calls = append(b.calls, c)
	b.mu.Unlock()
}

func (b *liveBackend) count(c string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, x := range b.calls {
		if x == c {
			n++
		}
	}
	return n
}

func (b *liveBackend) Kind() string       { return "dmr" }
func (b *liveBackend) Caps() backend.Caps { return backend.CapChat | backend.CapListModels }
func (b *liveBackend) ListModels(context.Context) ([]backend.Model, error) {
	b.record("list")
	if b.failList.Load() {
		return []backend.Model{}, errors.New("connection refused")
	}
	return []backend.Model{{ID: b.name + "-model"}}, nil
}
func (b *liveBackend) ChatStream(context.Context, string, []backend.Message) <-chan backend.StreamEvent {
	b.record("chat")
	ch := make(chan backend.StreamEvent, 2)
	ch <- backend.StreamEvent{Content: "hi"}
	ch <- backend.StreamEvent{Done: true}
	close(ch)
	return ch
}
func (b *liveBackend) DisplayName(id string) string { return id }
func (b *liveBackend) SameModel(a, c string) bool   { return a == c }

type pickerFixture struct {
	m     *Model
	reg   *registry.Registry
	sess  *registry.Session
	made  map[string]*liveBackend
	one   *registry.Entry
	two   *registry.Entry
	chats *atomic.Int32
}

const pickerBackends = `
backends:
  - {name: one, type: dmr, url: 'http://one.example:1', default: true}
  - {name: two, type: dmr, url: 'http://two.example:1'}
`

func pickerModel(t *testing.T, extra string) *pickerFixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(pickerBackends+extra), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(config.LoadOptions{Path: path, RequireFile: true, Getenv: func(string) string { return "" }})
	if err != nil {
		t.Fatal(err)
	}
	made := map[string]*liveBackend{}
	reg, err := registry.New(context.Background(), cfg, registry.Options{Factories: map[string]registry.Factory{
		"dmr": func(b config.Backend, _ config.Config) (backend.Backend, error) {
			lb := &liveBackend{name: b.Name}
			made[b.Name] = lb
			return lb, nil
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	sess := reg.NewSession()
	t.Cleanup(sess.Close)
	m := New(Options{
		Config:   cfg,
		Sessions: sess,
		Renderer: lipgloss.NewRenderer(io.Discard),
		User:     "user",
		Version:  "0.1.0",
		Session:  context.Background(),
	})
	m.width, m.height = 100, 30
	one, _ := reg.Get("one")
	two, _ := reg.Get("two")
	return &pickerFixture{m: m, reg: reg, sess: sess, made: made, one: one, two: two}
}

// drain runs cmd and feeds every message it produces back into the model,
// following batches. Ticks and blinks are skipped.
func drain(t *testing.T, m *Model, cmd tea.Cmd) {
	t.Helper()
	if cmd == nil {
		return
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		for _, c := range msg {
			drain(t, m, c)
		}
	case nil:
	default:
		if _, ok := msg.(streamMsg); !ok && !isUIMsg(msg) {
			return
		}
		_, next := m.Update(msg)
		drain(t, m, next)
	}
}

func isUIMsg(msg tea.Msg) bool {
	switch msg.(type) {
	case modelsMsg, healthMsg, customMsg, warmMsg:
		return true
	}
	return false
}

func TestPickerOpensWithBFromWelcomeAndModels(t *testing.T) {
	f := pickerModel(t, "")
	m := f.m
	if m.backend != f.one.Backend || m.backName != "one" {
		t.Fatalf("session starts on %q", m.backName)
	}
	drain(t, m, key(m, "b"))
	if m.screen != screenBackends {
		t.Fatalf("screen %v after b on welcome", m.screen)
	}
	view := m.View()
	for _, want := range []string{"one (this session)", "two", "one.example:1", "two.example:1", "1 model"} {
		if !strings.Contains(view, want) {
			t.Fatalf("picker lacks %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "a adds a custom URL") || strings.Contains(strings.Join(m.helpLabels(false), " "), "a add URL") {
		t.Fatal("custom URL hint shown while custom_urls is off")
	}
	key(m, "a")
	if m.bk.form != nil {
		t.Fatal("a opened the form while custom_urls is off")
	}
	key(m, "esc")
	if m.screen != screenWelcome {
		t.Fatalf("esc went to %v", m.screen)
	}
	drain(t, m, key(m, "x"))
	if m.screen != screenModels {
		t.Fatalf("screen %v", m.screen)
	}
	if !strings.Contains(m.View(), "Backend: one (dmr) · 1 model") {
		t.Fatalf("model list header:\n%s", m.View())
	}
	drain(t, m, key(m, "b"))
	if m.screen != screenBackends {
		t.Fatal("b on the model list did not open the picker")
	}
	for _, k := range m.list.KeyMap.PrevPage.Keys() {
		if k == "b" {
			t.Fatal("b still pages the model list")
		}
	}
}

func TestPickerSwitchEndsTheChatAndRebinds(t *testing.T) {
	f := pickerModel(t, "")
	m := f.m
	m.screen = screenModels
	m.modelID = "one-model"
	m.turns = []turn{{role: roleUser, content: "hello"}, {role: roleAssistant, content: "hi"}}
	m.summary = "earlier"
	drain(t, m, key(m, "b"))
	key(m, "down")
	drain(t, m, key(m, "enter"))
	if m.backend != f.two.Backend || m.backName != "two" || m.unloader != f.two.Tracker || m.gate != f.two.Gate {
		t.Fatalf("not rebound: %q", m.backName)
	}
	if m.turns != nil || m.modelID != "" || m.summary != "" || m.screen != screenModels {
		t.Fatalf("old chat kept: %v %q %q %v", m.turns, m.modelID, m.summary, m.screen)
	}
	if !strings.Contains(m.status, "The chat on one has ended") {
		t.Fatalf("status %q", m.status)
	}
	if f.one.Tracker.Count() != 0 || f.two.Tracker.Count() != 1 || f.sess.Current() != f.two {
		t.Fatalf("counts %d %d", f.one.Tracker.Count(), f.two.Tracker.Count())
	}
	if len(m.models) != 1 || m.models[0].ID != "two-model" {
		t.Fatalf("models %+v", m.models)
	}
	// Enter on the bound backend just returns to its model list.
	drain(t, m, key(m, "b"))
	drain(t, m, key(m, "enter"))
	if m.screen != screenModels || f.two.Tracker.Count() != 1 {
		t.Fatalf("re-select: %v %d", m.screen, f.two.Tracker.Count())
	}
}

func TestHealthDotFollowsListResults(t *testing.T) {
	f := pickerModel(t, "")
	m := f.m
	f.made["one"].failList.Store(true)
	drain(t, m, m.openModelsCmd())
	if h := f.one.Health(); h.State != registry.HealthDown {
		t.Fatalf("health after a failed list %+v", h)
	}
	if !strings.Contains(m.View(), "Backend: one") {
		t.Fatal("backend line missing")
	}
	f.made["one"].failList.Store(false)
	drain(t, m, key(m, "r"))
	if h := f.one.Health(); h.State != registry.HealthOK || h.Models != 1 {
		t.Fatalf("health after a good list %+v", h)
	}
}

func TestChatFailureTurnsTheDotRed(t *testing.T) {
	f := pickerModel(t, "")
	m := f.m
	f.one.Observe(nil, 1)
	m.screen = screenChat
	m.modelID = "one-model"
	m.finishStream(errors.New("connection reset by peer"))
	if f.one.Health().State != registry.HealthDown {
		t.Fatal("chat failure left the dot green")
	}
	if !strings.Contains(m.View(), "one · one-model") {
		t.Fatalf("chat title lacks the backend:\n%s", m.View())
	}
}

func (m *Model) openModelsCmd() tea.Cmd {
	_, cmd := m.openModels()
	return cmd
}

// openAIServer is an OpenAI-style fake for custom URLs that counts chats.
func openAIServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var chats atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("custom URL request carried credentials")
		}
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"remote-model"}]}`))
		case "/v1/chat/completions":
			chats.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &chats
}

func typeText(m *Model, s string) {
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)})
}

func TestCustomURLAddProbeConfirm(t *testing.T) {
	srv, chats := openAIServer(t)
	f := pickerModel(t, "backend_policy:\n  custom_urls: allowlist\n  allow_hosts: ['127.0.0.1']\n")
	m := f.m
	drain(t, m, key(m, "b"))
	if !strings.Contains(strings.Join(m.helpLabels(false), " "), "a add URL") {
		t.Fatal("custom URL key missing from the footer")
	}
	drain(t, m, key(m, "a"))
	if m.bk.form == nil {
		t.Fatal("a did not open the form")
	}
	if strings.Contains(strings.ToLower(m.View()), "key ›") {
		t.Fatal("the form asks for a key")
	}
	typeText(m, srv.URL)
	drain(t, m, key(m, "enter"))
	if m.bk.form == nil || m.bk.form.found == nil {
		t.Fatalf("probe result missing: %+v", m.bk.form)
	}
	if !strings.Contains(m.View(), "Found openai with 1 model") {
		t.Fatalf("probe view:\n%s", m.View())
	}
	if f.sess.Current() != f.one {
		t.Fatal("the session moved before the user chose to use the URL")
	}
	drain(t, m, key(m, "enter"))
	cur := f.sess.Current()
	if !cur.Custom || m.entry != cur || m.screen != screenModels || len(m.models) != 1 {
		t.Fatalf("not on the custom URL: %+v", cur)
	}

	// First chat asks before anything is sent.
	m.modelID = "remote-model"
	m.screen = screenChat
	m.input.SetValue("secret plans")
	key(m, "enter")
	if !m.hostAsk || m.streaming || chats.Load() != 0 {
		t.Fatalf("sent without asking: ask=%v streaming=%v chats=%d", m.hostAsk, m.streaming, chats.Load())
	}
	host := strings.TrimPrefix(srv.URL, "http://")
	if !strings.Contains(m.transcript(), "Send to "+host+"?") || !strings.Contains(m.transcript(), "uploaded files") {
		t.Fatalf("question missing:\n%s", m.transcript())
	}
	key(m, "n")
	if m.hostAsk || m.input.Value() != "secret plans" || chats.Load() != 0 {
		t.Fatal("cancel did not keep the text unsent")
	}
	key(m, "enter")
	drain(t, m, key(m, "y"))
	if chats.Load() != 1 {
		t.Fatalf("chats %d after confirming", chats.Load())
	}
	// Asked once per host.
	m.input.SetValue("more")
	drain(t, m, key(m, "enter"))
	if m.hostAsk || chats.Load() != 2 {
		t.Fatalf("asked again: %v %d", m.hostAsk, chats.Load())
	}

	// Removing the bound custom URL moves the session back.
	drain(t, m, key(m, "esc"))
	m.screen = screenModels
	drain(t, m, key(m, "b"))
	for i, e := range m.bk.entries {
		if e.Custom {
			m.bk.sel = i
		}
	}
	key(m, "d")
	if f.sess.Current() != f.one || m.entry != f.one || len(f.sess.Entries()) != 2 {
		t.Fatalf("after remove: %s", f.sess.Current().Name)
	}
}

func TestAdminBackendsNeedNoConfirmation(t *testing.T) {
	f := pickerModel(t, "")
	m := f.m
	m.modelID = "one-model"
	m.screen = screenChat
	m.input.SetValue("hello")
	drain(t, m, key(m, "enter"))
	if m.hostAsk || f.made["one"].count("chat") != 1 {
		t.Fatal("an admin backend asked for confirmation")
	}
}

func TestCustomURLRefusedByPolicyShowsError(t *testing.T) {
	f := pickerModel(t, "backend_policy:\n  custom_urls: allowlist\n  allow_hosts: ['llm.example.com']\n")
	m := f.m
	drain(t, m, key(m, "b"))
	drain(t, m, key(m, "a"))
	typeText(m, "http://169.254.169.254/latest")
	drain(t, m, key(m, "enter"))
	if m.bk.form.found != nil || !strings.Contains(m.bk.form.err, "never allowed") {
		t.Fatalf("form %+v", m.bk.form)
	}
	if len(f.sess.Entries()) != 2 {
		t.Fatal("a refused URL was added")
	}
}

func TestAdminEntriesAreReadOnly(t *testing.T) {
	f := pickerModel(t, "backend_policy:\n  custom_urls: allowlist\n  allow_hosts: ['127.0.0.1']\n")
	m := f.m
	drain(t, m, key(m, "b"))
	key(m, "e")
	if m.bk.form != nil || !strings.Contains(m.bk.note, "cannot be edited") {
		t.Fatal("admin entry opened for edit")
	}
	key(m, "d")
	if len(f.sess.Entries()) != 2 || !strings.Contains(m.bk.note, "cannot be removed") {
		t.Fatal("admin entry removed")
	}
}
