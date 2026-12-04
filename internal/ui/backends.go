package ui

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
	"github.com/UnixEU/ssh-llm-tui/internal/registry"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
)

// pickerState is the backend screen: the list of backends this session may
// use, and the form that adds or edits a custom URL.
type pickerState struct {
	sel     int
	from    screen
	note    string
	form    *customForm
	entries []*registry.Entry
}

// customForm adds a custom URL, or edits one when edit is set. The probe
// runs on enter; a second enter uses what it found.
type customForm struct {
	input   textinput.Model
	typeIdx int
	edit    *registry.Entry
	probing bool
	found   *registry.Entry
	err     string
}

type healthMsg struct{ name string }

type customMsg struct {
	gen   int
	entry *registry.Entry
	err   error
}

// pickerOn reports whether this session can switch backends.
func (m *Model) pickerOn() bool { return m.sessions != nil }

// applyEntry points the session's UI at e and its shared state.
func (m *Model) applyEntry(e *registry.Entry) {
	m.entry = e
	m.backend = e.Backend
	m.backName = e.Name
	m.gate = e.Gate
	m.unloader = e.Tracker
	m.resolver = e.Resolver
	m.learned = e.Learned
	m.hubc = e.Hub
	m.pulls = e.Pulls
}

// probeCmd checks e's health in the background. force skips the cache.
func (m *Model) probeCmd(e *registry.Entry, force bool) tea.Cmd {
	if e == nil {
		return nil
	}
	parent := m.session
	if parent == nil {
		parent = context.Background()
	}
	return func() tea.Msg {
		e.Probe(parent, force)
		return healthMsg{name: e.Name}
	}
}

// observe records a list or chat result on the bound backend's dot.
func (m *Model) observe(err error, models int) {
	if m.entry != nil {
		m.entry.Observe(err, models)
	}
}

func (m *Model) openBackends() (tea.Model, tea.Cmd) {
	if !m.pickerOn() {
		return m, nil
	}
	from := m.screen
	if from != screenWelcome {
		from = screenModels
	}
	m.bk = &pickerState{from: from}
	m.refreshEntries()
	for i, e := range m.bk.entries {
		if e == m.entry {
			m.bk.sel = i
		}
	}
	m.screen = screenBackends
	return m, m.probeAll(false)
}

func (m *Model) refreshEntries() {
	m.bk.entries = m.sessions.Entries()
	if m.bk.sel >= len(m.bk.entries) {
		m.bk.sel = max(0, len(m.bk.entries)-1)
	}
}

func (m *Model) probeAll(force bool) tea.Cmd {
	var cmds []tea.Cmd
	for _, e := range m.bk.entries {
		cmds = append(cmds, m.probeCmd(e, force))
	}
	return tea.Batch(cmds...)
}

func (m *Model) selectedEntry() *registry.Entry {
	if m.bk == nil || m.bk.sel < 0 || m.bk.sel >= len(m.bk.entries) {
		return nil
	}
	return m.bk.entries[m.bk.sel]
}

func (m *Model) onBackendsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.bk == nil {
		m.screen = screenModels
		return m, nil
	}
	if m.bk.form != nil {
		return m.onFormKey(msg)
	}
	switch msg.String() {
	case "esc", "b":
		m.screen = m.bk.from
		m.bk = nil
		return m, nil
	case "up", "k":
		if m.bk.sel > 0 {
			m.bk.sel--
		}
	case "down", "j":
		if m.bk.sel < len(m.bk.entries)-1 {
			m.bk.sel++
		}
	case "r":
		m.bk.note = "Checking every backend…"
		return m, m.probeAll(true)
	case "a":
		if !m.sessions.CustomOn() {
			return m, nil
		}
		m.bk.form = newCustomForm(nil)
		return m, textinput.Blink
	case "e":
		if e := m.selectedEntry(); e != nil && e.Custom {
			m.bk.form = newCustomForm(e)
			return m, textinput.Blink
		}
		m.bk.note = "Backends from the server config cannot be edited here."
	case "d":
		e := m.selectedEntry()
		if e == nil || !e.Custom {
			m.bk.note = "Backends from the server config cannot be removed."
			return m, nil
		}
		if err := m.sessions.RemoveCustom(e); err != nil {
			m.bk.note = err.Error()
			return m, nil
		}
		m.bk.note = "Removed " + e.URL + "."
		m.refreshEntries()
		if cur := m.sessions.Current(); cur != m.entry {
			m.resetForBackend(cur)
			m.bk.note += " This session is back on " + cur.Name + "."
		}
	case "enter":
		if e := m.selectedEntry(); e != nil {
			return m.switchBackend(e)
		}
	}
	return m, nil
}

func newCustomForm(edit *registry.Entry) *customForm {
	in := textinput.New()
	in.Prompt = "URL › "
	in.Placeholder = "http://host:port"
	in.CharLimit = 512
	in.Width = 60
	f := &customForm{input: in, edit: edit}
	if edit != nil {
		in.SetValue(edit.URL)
		for i, t := range registry.CustomTypes {
			if t == edit.Kind {
				f.typeIdx = i
			}
		}
		f.input = in
	}
	f.input.Focus()
	return f
}

func (f *customForm) typ() string { return registry.CustomTypes[f.typeIdx] }

func (m *Model) onFormKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	f := m.bk.form
	if f.probing {
		if msg.String() == "esc" {
			m.gen++
			if m.cancel != nil {
				m.cancel()
				m.cancel = nil
			}
			f.probing = false
		}
		return m, nil
	}
	switch msg.String() {
	case "esc":
		if f.found != nil {
			m.bk.note = "Added " + f.found.URL + ". Select it and press enter to use it."
		}
		m.bk.form = nil
		m.refreshEntries()
		return m, nil
	case "tab", "shift+tab":
		n := len(registry.CustomTypes)
		if msg.String() == "tab" {
			f.typeIdx = (f.typeIdx + 1) % n
		} else {
			f.typeIdx = (f.typeIdx + n - 1) % n
		}
		f.found, f.err = nil, ""
		return m, nil
	case "enter":
		if f.found != nil {
			e := f.found
			m.bk.form = nil
			m.refreshEntries()
			return m.switchBackend(e)
		}
		raw := strings.TrimSpace(f.input.Value())
		if raw == "" {
			return m, nil
		}
		f.probing, f.err = true, ""
		ctx, gen := m.begin()
		typ, edit, sess := f.typ(), f.edit, m.sessions
		return m, func() tea.Msg {
			var (
				e   *registry.Entry
				err error
			)
			if edit != nil {
				e, err = sess.ReplaceCustom(ctx, edit, raw, typ)
			} else {
				e, err = sess.AddCustom(ctx, raw, typ)
			}
			return customMsg{gen: gen, entry: e, err: err}
		}
	}
	var cmd tea.Cmd
	f.input, cmd = f.input.Update(msg)
	f.found, f.err = nil, ""
	return m, cmd
}

func (m *Model) onCustom(msg customMsg) (tea.Model, tea.Cmd) {
	if msg.gen != m.gen || m.bk == nil || m.bk.form == nil {
		return m, nil
	}
	f := m.bk.form
	f.probing = false
	if msg.err != nil {
		f.err = oneLine(msg.err)
		return m, nil
	}
	f.found = msg.entry
	if f.edit != nil {
		f.edit = msg.entry
		if m.entry != nil && m.sessions.Current() == msg.entry && m.entry != msg.entry {
			// The session was on the old address; it moved with the edit.
			m.resetForBackend(msg.entry)
		}
	}
	m.refreshEntries()
	return m, nil
}

// switchBackend binds the session to e. The chat and model on the old
// backend end; the old backend unloads only through its session count,
// which honours manage_lifecycle.
func (m *Model) switchBackend(e *registry.Entry) (tea.Model, tea.Cmd) {
	if e == m.entry {
		m.bk = nil
		m.status = ""
		return m.openModels()
	}
	if err := m.sessions.Bind(e); err != nil {
		m.bk.note = err.Error()
		return m, nil
	}
	old := m.backName
	hadChat := len(m.turns) > 0 || m.modelID != ""
	m.resetForBackend(e)
	m.bk = nil
	m.status = "Using " + e.Name + "."
	if hadChat {
		m.status = "Using " + e.Name + ". The chat on " + old + " has ended."
	}
	_, cmd := m.openModels()
	return m, tea.Batch(cmd, m.probeCmd(e, false))
}

// resetForBackend ends everything tied to the old backend and points the
// UI at e.
func (m *Model) resetForBackend(e *registry.Entry) {
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	m.gen++
	m.streaming = false
	m.compressing = false
	m.resetLiveReply()
	m.applyEntry(e)
	m.turns = nil
	m.modelID = ""
	m.models = nil
	_ = m.list.SetItems(nil)
	m.usage = nil
	m.pendingUsage = nil
	m.usageTurns = 0
	m.summary = ""
	m.ctxSize = 0
	m.ctxDetected = 0
	m.ctxConfirm = false
	m.ctxNote = ""
	m.budget = m.baseBudget
	m.noVision = nil
	m.fit = nil
	m.hub = nil
	m.hostAsk = false
	m.clearErr()
}

// customHost is the host chat would go to when the session is on a custom
// URL, or "" for an admin backend.
func (m *Model) customHost() string {
	if m.entry == nil || !m.entry.Custom {
		return ""
	}
	if u, err := url.Parse(m.entry.URL); err == nil && u.Host != "" {
		return u.Host
	}
	return m.entry.URL
}

// needsHostOK reports whether the next chat request needs the user to
// confirm the custom host first.
func (m *Model) needsHostOK() bool {
	h := m.customHost()
	return h != "" && !m.hostOK[h]
}

func (m *Model) onHostAskKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "y", "Y":
		if m.hostOK == nil {
			m.hostOK = map[string]bool{}
		}
		m.hostOK[m.customHost()] = true
		m.hostAsk = false
		return m.submit()
	case "n", "N", "esc":
		m.hostAsk = false
		m.status = "Nothing was sent."
		return m, nil
	}
	return m, nil
}

func (m *Model) hostAskText() string {
	return fmt.Sprintf("Send to %s? This is a custom URL, not a server from the admin list. Your chat text and the content of uploaded files you include will be sent there. y send · n cancel", m.customHost())
}

// healthDot is the coloured dot for e's last known health.
func (m *Model) healthDot(e *registry.Entry) string {
	if e == nil {
		return ""
	}
	switch e.Health().State {
	case registry.HealthOK:
		return m.theme.ok.Render("●")
	case registry.HealthDown:
		return m.theme.err.Render("●")
	}
	return m.theme.muted.Render("○")
}

// backendTitle is the chat title prefix: dot and backend name.
func (m *Model) backendTitle() string {
	if !m.pickerOn() || m.entry == nil {
		return ""
	}
	return m.healthDot(m.entry) + " " + m.entry.Name
}

// backendLine is the model list header line about the bound backend.
func (m *Model) backendLine() string {
	if !m.pickerOn() || m.entry == nil {
		return ""
	}
	e := m.entry
	line := "Backend: " + e.Name + " (" + typeLabel(e) + ")"
	if !m.fetching && m.errText == "" && len(m.models) > 0 {
		line += " · " + plural(len(m.models), "model", "models")
	}
	return m.healthDot(e) + " " + m.theme.muted.Render(line+" · b backends")
}

// typeLabel is the kind, with the server's own description when it has
// more to say, such as "llama.cpp router, build b1".
func typeLabel(e *registry.Entry) string {
	t := e.Type()
	d := e.Describe()
	if d == "" || d == t {
		if h := e.Health().Detail; h != "" && h != t {
			return h
		}
		return t
	}
	return d
}

// capChips lists the features that change what the UI offers.
func capChips(b backend.Backend) string {
	c := b.Caps()
	var out []string
	for _, n := range []struct {
		c    backend.Caps
		name string
	}{
		{backend.CapLoad, "load"},
		{backend.CapUnload, "unload"},
		{backend.CapConfigure, "configure"},
		{backend.CapReadCtx, "ctx"},
		{backend.CapRunning, "running"},
		{backend.CapPull, "pull"},
		{backend.CapLocalResources, "local"},
	} {
		if c.Has(n.c) {
			out = append(out, "["+n.name+"]")
		}
	}
	if len(out) == 0 {
		return "[chat]"
	}
	return strings.Join(out, " ")
}

func hostOf(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	return raw
}

func (m *Model) viewBackends() string {
	header := m.headerBlock("Backends", "v"+m.version)
	if m.bk == nil {
		return header
	}
	if m.bk.form != nil {
		return joinLines(header, "", m.viewForm())
	}
	var rows []string
	for i, e := range m.bk.entries {
		h := e.Health()
		cursor := "  "
		if i == m.bk.sel {
			cursor = m.theme.accent.Render("› ")
		}
		name := e.Name
		if e == m.entry {
			name += " (this session)"
		}
		if e.Custom {
			name += " · custom"
		}
		count := ""
		if h.Models >= 0 {
			count = plural(h.Models, "model", "models")
		}
		flags := ""
		if b, ok := m.cfg.Backend(e.Name); ok && !e.Custom && b.TLS.InsecureSkipVerify {
			flags = " · " + m.theme.err.Render("TLS not verified")
		}
		line1 := cursor + m.healthDot(e) + " " + m.theme.title.Render(name) + "  " + m.theme.text.Render(typeLabel(e)) + "  " + m.theme.muted.Render(hostOf(e.URL)) + flags
		detail := capChips(e.Backend)
		if count != "" {
			detail += " · " + count
		}
		if h.State == registry.HealthDown && h.Err != "" {
			detail += " · " + m.theme.err.Render(h.Err)
		}
		rows = append(rows, m.clipWidth(line1), m.clipWidth("    "+m.theme.muted.Render(detail)))
	}
	hint := "Enter uses the selected backend for this session. The chat on the current one ends."
	if m.sessions.CustomOn() {
		hint += " a adds a custom URL (no key; kept for this session only)."
	}
	parts := []string{header, m.theme.muted.Width(max(1, m.width)).Render(hint), ""}
	parts = append(parts, rows...)
	if m.bk.note != "" {
		parts = append(parts, "", m.theme.status.Render(m.bk.note))
	}
	return joinLines(parts...)
}

func (m *Model) viewForm() string {
	f := m.bk.form
	title := "Add a custom URL"
	if f.edit != nil {
		title = "Edit " + f.edit.Name
	}
	var types []string
	for i, t := range registry.CustomTypes {
		if i == f.typeIdx {
			types = append(types, m.theme.accent.Render("["+t+"]"))
		} else {
			types = append(types, m.theme.muted.Render(t))
		}
	}
	lines := []string{
		m.theme.title.Render(title),
		"",
		f.input.View(),
		"Type: " + strings.Join(types, " ") + m.theme.muted.Render("  (tab to change; auto probes the server)"),
		"",
		m.theme.muted.Render("No key can be set: a custom URL is sent requests without credentials. It is kept for this session only."),
	}
	switch {
	case f.probing:
		lines = append(lines, "", m.theme.spinner.Render(m.spinner.View()+" ")+m.theme.status.Render("Checking the server…"))
	case f.err != "":
		lines = append(lines, "", m.theme.err.Width(max(1, m.width-4)).Render(f.err))
	case f.found != nil:
		h := f.found.Health()
		found := "Found " + typeLabel(f.found)
		if h.Models >= 0 {
			found += " with " + plural(h.Models, "model", "models")
		}
		lines = append(lines, "", m.theme.ok.Render(found+"."), m.theme.muted.Render("Enter uses it for this session. Esc keeps it in the list."))
	}
	return m.boxed(strings.Join(lines, "\n"))
}

func (m *Model) backendsHelp(short bool) []string {
	if m.bk != nil && m.bk.form != nil {
		if short {
			return []string{"enter", "tab", "esc"}
		}
		if m.bk.form.found != nil {
			return []string{"enter use", "esc back"}
		}
		return []string{"enter check", "tab type", "esc back"}
	}
	keys, shortKeys := []string{"enter use", "r re-check"}, []string{"enter", "r"}
	if m.sessions != nil && m.sessions.CustomOn() {
		keys = append(keys, "a add URL")
		shortKeys = append(shortKeys, "a")
	}
	if e := m.selectedEntry(); e != nil && e.Custom {
		keys = append(keys, "e edit", "d remove")
		shortKeys = append(shortKeys, "e", "d")
	}
	keys = append(keys, "esc back", "ctrl+q exit")
	shortKeys = append(shortKeys, "esc", "ctrl+q")
	if short {
		return shortKeys
	}
	return keys
}
