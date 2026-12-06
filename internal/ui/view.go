package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/UnixEU/ssh-llm-tui/internal/gpuinfo"
	"github.com/UnixEU/ssh-llm-tui/internal/sysstat"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// View renders the current screen. The help bar is the last lines and the
// whole view is exactly the terminal height, so the bar is not scrolled away.
func (m *Model) View() string {
	if m.width < 1 || m.height < 1 {
		return ""
	}
	footer := m.helpBar()
	fh := lineCount(footer)
	if fh >= m.height {
		return m.exact(footer, m.height, true)
	}
	bodyH := m.height - fh
	m.layoutBody(bodyH)
	var body string
	switch m.screen {
	case screenWelcome:
		body = m.viewWelcome()
	case screenModels:
		body = m.viewModels()
	case screenLoading:
		body = m.viewLoading()
	case screenChat:
		body = m.viewChat(bodyH)
	case screenContext:
		body = m.viewContext()
	case screenTarget:
		body = m.viewTarget()
	case screenFit:
		body = m.viewFit()
	case screenChanges:
		body = m.viewChanges(bodyH)
	case screenCtxInfo:
		body = m.viewCtxPanel()
	case screenFiles:
		body = m.viewFiles(bodyH)
	case screenHub:
		body = m.viewHub(bodyH)
	case screenErrDetail:
		body = m.viewErrDetail()
	case screenBackends:
		body = m.viewBackends()
	default:
		body = "ssh-llm-tui"
	}
	body = m.exact(body, bodyH, m.screen == screenChat)
	if footer == "" {
		return body
	}
	if body == "" {
		return footer
	}
	return body + "\n" + footer
}

func (m *Model) viewWelcome() string {
	if raw, ok := readBanner(m.cfg.Welcome.BannerFile); ok {
		if centered, fit := centerBanner(raw, m.width); fit {
			art := m.paintBanner(centered)
			if block := m.statusBlock(); block != "" {
				return joinLines(block, art)
			}
			return art
		}
	}
	header := m.headerBlock(m.cfg.Welcome.Title, "v"+m.version)
	who := m.theme.subtitle.Render("signed in as " + m.user)
	body := ""
	if strings.TrimSpace(m.cfg.Welcome.Message) != "" {
		body = m.boxed(m.cfg.Welcome.Message)
	}
	if body == "" {
		body = m.theme.title.Render(m.cfg.Welcome.Title)
	}
	hint := m.theme.accent.Render(nonEmpty(m.cfg.Welcome.Hint, "Press any key to continue"))
	extra := ""
	if m.errText != "" {
		extra = m.theme.err.Width(max(1, m.width)).Render(m.errText)
		if m.hasErrDetail() && !strings.Contains(m.errText, fullErrorHint) {
			extra += "\n" + m.theme.muted.Render(fullErrorHint)
		}
	} else if m.status != "" {
		extra = m.theme.muted.Render(m.status)
	}
	return joinLines(header, who, "", body, "", hint, extra)
}

func (m *Model) viewModels() string {
	header := m.headerBlock(m.cfg.Models.Title, "v"+m.version)
	var main string
	switch {
	case m.fetching:
		main = m.theme.spinner.Render(m.spinner.View()+" ") + m.theme.status.Render(nonEmpty(m.cfg.Models.Loading, "Fetching models…"))
	case m.errText != "":
		lines := []string{
			"Could not list models on " + m.backendLabel() + ".",
			"",
			"URL: " + m.backendURL(),
			m.errText,
			"",
			"Press r to retry.",
		}
		if m.hasErrDetail() && !strings.Contains(m.errText, fullErrorHint) {
			lines = append(lines, fullErrorHint)
		}
		main = m.boxed(strings.Join(lines, "\n"))
	case len(m.models) == 0:
		empty := m.cfg.Models.Empty
		if m.hubReady() {
			empty = strings.TrimRight(empty, "\n") + "\n\nOr press p to search Docker Hub and pull one from here."
		}
		main = m.boxed(empty)
	default:
		main = m.list.View()
	}
	hintText := m.cfg.Models.Hint
	if m.status != "" && !m.fetching {
		hintText = m.status
	}
	if n := m.activePulls(); n > 0 {
		hintText = strings.TrimSpace(hintText + " " + plural(n, "download", "downloads") + " running, p shows progress.")
	}
	hint := ""
	if strings.TrimSpace(hintText) != "" {
		hint = m.theme.muted.Width(max(1, m.width)).Render(hintText)
	}
	if line := m.backendLine(); line != "" {
		return joinLines(header, m.clipWidth(line), hint, main)
	}
	return joinLines(header, hint, main)
}

func (m *Model) viewLoading() string {
	title := m.cfg.Loading.Title
	if m.loadKind == loadUnload {
		title = "Freeing the GPU"
	}
	if m.loadKind == loadProbe {
		title = "Checking memory"
	}
	header := m.headerBlock(title, "v"+m.version)
	line := m.theme.spinner.Render(m.spinner.View()+" ") + m.theme.text.Render(m.status)
	noteText := "Other SSH sessions share this GPU. A model change here unloads runners for everyone."
	if m.loadKind == loadProbe {
		noteText = "Reading the model size and the free GPU and system memory. Nothing is loaded yet."
	}
	note := m.theme.muted.Width(max(1, m.width)).Render(noteText)
	return joinLines(header, "", m.boxed(line), "", note)
}

func (m *Model) viewChat(bodyH int) string {
	right := m.displayName(m.modelID)
	if bt := m.backendTitle(); bt != "" && right != "" {
		right = bt + " · " + right
	}
	if right != "" {
		right += " · " + m.ctxGauge()
		if m.ctxSize > 0 {
			right += " · " + targetShort(m.target)
		}
	}
	if right == "" {
		right = "v" + m.version
	}
	title := m.cfg.Chat.Title
	if m.editActive() {
		title += " · EDIT"
		if n := m.workspace().Pending(); n > 0 {
			title += fmt.Sprintf(" · %d to review", n)
		}
	}
	inputH := 1
	if !m.compact() && bodyH >= 10 {
		inputH = 3
	}
	status := m.statusText()
	statusH := 0
	if status != "" {
		statusH = 1
	}
	maxHeader := bodyH - inputH - statusH - 1
	if maxHeader < 1 {
		status = ""
		statusH = 0
		maxHeader = bodyH - inputH - 1
	}
	if maxHeader < 1 {
		maxHeader = 0
	}
	header := ""
	if maxHeader > 0 {
		header = m.fitHeader(title, right, maxHeader)
	}
	headerH := 0
	if header != "" {
		headerH = lineCount(header)
	}
	vpH := bodyH - headerH - statusH - inputH
	if vpH < 1 {
		status = ""
		statusH = 0
		vpH = bodyH - headerH - inputH
	}
	if vpH < 1 && inputH > 0 {
		inputH = bodyH - headerH
		if inputH < 0 {
			inputH = 0
		}
		vpH = bodyH - headerH - inputH
	}
	if vpH < 1 {
		header = ""
		headerH = 0
		vpH = bodyH - inputH
		if vpH < 1 {
			vpH = bodyH
			inputH = 0
		}
	}
	var parts []string
	box, boxH := m.chatFileBox(vpH - 1)
	vpH -= boxH
	if vpH < 1 {
		vpH = bodyH - headerH - statusH - inputH
		box = ""
		boxH = 0
		if vpH < 1 {
			vpH = 1
		}
	}
	m.chatVpTop = headerH
	m.chatVpH = vpH
	if m.viewport.Width != m.width || m.viewport.Height != vpH {
		m.viewport.Width = m.width
		m.viewport.Height = vpH
		m.syncTranscript(m.viewport.AtBottom())
	}
	if headerH > 0 {
		parts = append(parts, header)
	}
	if vpH > 0 {
		parts = append(parts, m.viewport.View())
	}
	if statusH > 0 {
		parts = append(parts, status)
	}
	if box != "" {
		parts = append(parts, box)
	}
	if inputH > 0 {
		parts = append(parts, m.inputBlock(inputH))
	}
	return strings.Join(parts, "\n")
}

func (m *Model) statusText() string {
	if m.hostAsk {
		return m.clipWidth(m.theme.status.Render("Send to " + m.customHost() + "? y send · n cancel"))
	}
	if m.errText != "" {
		line := m.errText
		if i := strings.IndexByte(line, '\n'); i >= 0 {
			line = line[:i]
		}
		return m.clipWidth(m.theme.err.Render(line))
	}
	if m.compressing {
		return m.clipWidth(m.theme.status.Render(m.spinner.View() + " Compressing the history… ctrl+c cancels"))
	}
	if m.streaming && !m.thinkingNow() && strings.TrimSpace(m.partial) != "" {
		return m.clipWidth(m.theme.status.Render("Generating…"))
	}
	if m.streaming && strings.TrimSpace(m.partial) == "" && strings.TrimSpace(m.partialR) == "" && !m.think.InThink() {
		return m.clipWidth(m.theme.status.Render("Generating…"))
	}
	return ""
}

func (m *Model) inputBlock(h int) string {
	field := m.clipWidth(m.input.View())
	if h <= 1 || m.width < 8 {
		return field
	}
	inner := m.width - 4
	if inner < 1 {
		return field
	}
	boxed := m.theme.input.Width(inner).Render(m.input.View())
	return m.exact(boxed, h, false)
}

func (m *Model) helpBar() string {
	full := m.helpLabels(false)
	short := m.helpLabels(true)
	maxLines := 2
	if m.height <= 10 {
		maxLines = 1
	}
	lines := wrapParts(m.width, "  ·  ", full)
	if len(lines) > maxLines {
		lines = wrapParts(m.width, "  ·  ", short)
	}
	if len(lines) > maxLines {
		lines = wrapParts(m.width, " ", short)
	}
	if len(lines) > maxLines {
		lines = []string{fitOneLine(m.width, short)}
	}
	if len(lines) == 0 {
		lines = []string{"ctrl+q exit"}
	}
	painted := make([]string, 0, len(lines))
	for _, line := range lines {
		painted = append(painted, m.paintBar(line))
	}
	return strings.Join(painted, "\n")
}

func (m *Model) helpLabels(short bool) []string {
	switch m.screen {
	case screenWelcome:
		if short {
			keys := []string{"any key", "ctrl+q"}
			if m.pickerOn() {
				keys = []string{"any key", "b", "ctrl+q"}
			}
			if m.hasErrDetail() {
				return append([]string{"e"}, keys...)
			}
			return keys
		}
		keys := []string{"any key continue", "ctrl+q exit"}
		if m.pickerOn() {
			keys = []string{"any key continue", "b backends", "ctrl+q exit"}
		}
		if m.hasErrDetail() {
			return append([]string{"e full error"}, keys...)
		}
		return keys
	case screenModels:
		keys, shortKeys := []string{"enter select", "r refresh"}, []string{"enter", "r"}
		if m.hubReady() {
			keys = append(keys, "p pull from Docker Hub")
			shortKeys = append(shortKeys, "p")
		}
		if m.pickerOn() {
			keys = append(keys, "b backends")
			shortKeys = append(shortKeys, "b")
		}
		if m.hasErrDetail() {
			keys = append(keys, "e full error")
			shortKeys = append(shortKeys, "e")
		}
		keys = append(keys, "ctrl+q exit")
		shortKeys = append(shortKeys, "ctrl+q")
		if short {
			return shortKeys
		}
		return keys
	case screenLoading:
		if short {
			return []string{"ctrl+q"}
		}
		return []string{"ctrl+q exit"}
	case screenContext, screenTarget, screenFit:
		return m.fitHelp(short)
	case screenChanges:
		return m.changesHelp(short)
	case screenCtxInfo:
		return m.ctxHelp(short)
	case screenFiles:
		return m.filesHelp(short)
	case screenHub:
		return m.hubHelp(short)
	case screenErrDetail:
		return m.errHelp(short)
	case screenBackends:
		return m.backendsHelp(short)
	default:
		if short {
			out := []string{"enter", "ctrl+t", "ctrl+r", "ctrl+n", "ctrl+o", "ctrl+x", "ctrl+f"}
			if m.editsReady() {
				out = append(out, "ctrl+e")
			}
			return append(out, "up/down", "pgup", "esc", "ctrl+q")
		}
		md := "ctrl+r raw"
		if !m.markdown {
			md = "ctrl+r render"
		}
		opts := []string{"enter send", "ctrl+t thinking", md, "ctrl+n model"}
		if m.configures() {
			opts = append(opts, "ctrl+o options")
		}
		opts = append(opts, "ctrl+x context", "ctrl+f files", "ctrl+p preview")
		if m.editsReady() {
			opts = append(opts, "ctrl+e changes")
		}
		mouse := "ctrl+g wheel"
		if m.mouseOn {
			mouse = "ctrl+g select"
		}
		return append(opts, "up/down line", "pgup page", mouse, "esc welcome", "ctrl+q exit")
	}
}

func (m *Model) headerBlock(title, right string) string {
	return m.composeHeader(title, right, m.statusMaxRows())
}

// fitHeader is headerBlock with at most maxH lines.
func (m *Model) fitHeader(title, right string, maxH int) string {
	if maxH < 1 {
		return ""
	}
	return m.composeHeader(title, right, min(maxH, m.statusMaxRows()))
}

// statusMaxRows is how many lines the status block may use (STATUS_ROWS).
func (m *Model) statusMaxRows() int {
	if n := m.cfg.GPU.StatusRows; n > 0 {
		return n
	}
	return 4
}

// composeHeader puts the title on the left of the first line and the
// status block, right-aligned as one unit, on the right. Every screen gets
// the same block height. The title is shortened before it can touch the
// block.
func (m *Model) composeHeader(title, right string, maxRows int) string {
	left := title
	if right != "" && !strings.HasPrefix(right, "v") {
		left = title + " · " + right
	}
	rows := m.statusData()
	if len(rows) == 0 || m.width < 1 {
		return m.theme.titleLine(m.width, left, "v"+m.version)
	}
	const minTitle = 12
	gap := 2
	leftW := lipgloss.Width(left)
	if strings.TrimSpace(left) == "" {
		leftW, gap = 0, 0
	}
	minBlock := minStatusWidth(rows)
	avail := m.width - leftW - gap
	if avail < minBlock {
		if m.width-minBlock-gap < min(minTitle, leftW) {
			// Too narrow for both: keep the title.
			return m.theme.titleLine(m.width, left, "")
		}
		avail = minBlock
		left = ansi.Truncate(left, m.width-minBlock-gap, "…")
		leftW = lipgloss.Width(left)
	}
	lines := renderStatus(m.theme.r, rows, avail, maxRows)
	if len(lines) == 0 {
		return m.theme.titleLine(m.width, left, "v"+m.version)
	}
	blockW := lipgloss.Width(lines[0])
	indent := strings.Repeat(" ", max(0, m.width-blockW))
	out := make([]string, 0, len(lines))
	first := indent + lines[0]
	if leftW > 0 {
		leftS := m.theme.title.Render(left)
		first = leftS + strings.Repeat(" ", max(gap, m.width-lipgloss.Width(leftS)-blockW)) + lines[0]
		first = m.clipWidth(first)
	}
	out = append(out, first)
	for _, ln := range lines[1:] {
		out = append(out, indent+ln)
	}
	return strings.Join(out, "\n")
}

// statusBlock is the status table alone, right-aligned (welcome banner).
func (m *Model) statusBlock() string {
	lines := renderStatus(m.theme.r, m.statusData(), m.width, m.statusMaxRows())
	if len(lines) == 0 {
		return ""
	}
	indent := strings.Repeat(" ", max(0, m.width-lipgloss.Width(lines[0])))
	for i := range lines {
		lines[i] = indent + lines[i]
	}
	return strings.Join(lines, "\n")
}

func (m *Model) statusData() []statusRow {
	var sys *sysstat.Snapshot
	if !m.localResources() {
		// The figures are this host's, not the backend's.
		return statusRows(nil, nil, "remote backend", m.gpuThresholds())
	}
	if m.sys != nil && m.cfg.SysStatsOn() {
		s := m.sys.Snapshot()
		sys = &s
	}
	var gpus []gpuinfo.GPU
	note := ""
	if m.gpu != nil {
		snap := m.gpu.Snapshot()
		switch {
		case snap.Disabled:
		case !snap.OK || len(snap.GPUs) == 0:
			note = strings.TrimSpace(strings.TrimPrefix(nonEmpty(snap.Message, "GPU n/a"), "GPU "))
		default:
			gpus = snap.GPUs
		}
	}
	return statusRows(gpus, sys, note, m.gpuThresholds())
}

// chatFileBox is the full-width file dock. maxH is how many lines the chat
// body can spare. Unfocused is one summary line. Focused is a title plus
// FILES_BOX_ROWS file lines.
func (m *Model) chatFileBox(maxH int) (string, int) {
	if m.files == nil || maxH < 1 {
		return "", 0
	}
	box := m.renderFileBox(false)
	h := lineCount(box)
	if h > maxH || h < 1 {
		return "", 0
	}
	return box, h
}

func (m *Model) clampFileTop(n, rows int) {
	if rows < 1 {
		rows = 1
	}
	maxTop := n - rows
	if maxTop < 0 {
		maxTop = 0
	}
	if m.fileTop < 0 {
		m.fileTop = 0
	}
	if m.fileTop > maxTop {
		m.fileTop = maxTop
	}
}

func scrollGlyph(index, top, rows, total int) string {
	if total <= rows {
		return " "
	}
	last := top + rows - 1
	if index == top && top > 0 {
		return "↑"
	}
	if index == last && last < total-1 {
		return "↓"
	}
	// Thumb sits on the row closest to the window's place in the list.
	span := total - rows
	if span < 1 {
		span = 1
	}
	thumb := top + (top*rows)/span
	if thumb < top {
		thumb = top
	}
	if thumb > last {
		thumb = last
	}
	if index == thumb {
		return "█"
	}
	return "│"
}

func humanSize(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	if n < 1024*1024 {
		return fmt.Sprintf("%d KiB", (n+512)/1024)
	}
	mb := float64(n) / (1024 * 1024)
	return fmt.Sprintf("%.1f MiB", mb)
}

func fitMiddle(width int, left, name, right string) string {
	if width < 1 {
		return ""
	}
	lr := []rune(left)
	rr := []rune(right)
	nr := []rune(name)
	room := width - len(lr) - len(rr)
	if room < 1 {
		all := append(append(lr, nr...), rr...)
		if len(all) > width {
			if width == 1 {
				return "…"
			}
			all = append(all[:width-1], '…')
		}
		return string(all)
	}
	if len(nr) > room {
		if room == 1 {
			nr = []rune("…")
		} else {
			nr = append(nr[:room-1], '…')
		}
	}
	pad := room - len(nr)
	return left + string(nr) + strings.Repeat(" ", pad) + right
}

func (m *Model) paintBar(line string) string {
	line = m.clipWidth(line)
	return m.theme.bar.Width(max(1, m.width)).Render(line)
}

func (m *Model) transcript() string {
	width := m.viewport.Width
	if width < 1 {
		width = m.width
	}
	if width < 1 {
		width = 1
	}
	you := nonEmpty(m.cfg.Chat.YouLabel, "you")
	var blocks []string
	for _, item := range m.turns {
		blocks = append(blocks, m.renderTurn(item, width, you, false))
	}
	if (m.streaming && !m.compressing) || m.partial != "" || m.partialR != "" || m.think.InThink() {
		blocks = append(blocks, m.renderTurn(turn{
			role:          roleAssistant,
			content:       m.partial,
			reasoning:     m.partialR,
			reasoningOpen: m.liveOpen,
			thinkFor:      m.liveElapsed(),
		}, width, you, true))
	}
	if len(blocks) == 0 {
		return m.theme.muted.Width(width).Render("Ask something to start. The conversation stays in this SSH session.")
	}
	return strings.Join(blocks, "\n\n")
}

func (m *Model) renderTurn(item turn, width int, you string, live bool) string {
	switch item.role {
	case roleNote:
		return m.theme.note.Width(width).Render("· " + item.content)
	case roleUser:
		return m.theme.youLabel.Render(you) + "\n" + m.theme.user.Width(width).Render(item.content)
	default:
		name := m.displayName(m.modelID)
		if name == "" {
			name = "model"
		}
		lines := []string{m.theme.modelLabel.Render(name)}
		if ind := m.reasoningIndicator(item, width, live); ind != "" {
			lines = append(lines, ind)
		}
		body := ""
		if item.content != "" {
			// A live reply stays plain text so tokens don't flicker through a
			// half-parsed document. Glamour runs once the reply is finished.
			if live || !m.markdown {
				body = m.theme.assistant.Width(width).Render(item.content)
			} else {
				body = m.renderAssistantMarkdown(item.content, width)
			}
		}
		if live {
			body += m.theme.accent.Render("▌")
		}
		if body != "" {
			lines = append(lines, body)
		}
		return strings.Join(lines, "\n")
	}
}

func (m *Model) reasoningIndicator(item turn, width int, live bool) string {
	thinking := live && m.thinkingNow()
	has := strings.TrimSpace(item.reasoning) != "" || thinking
	if !has {
		return ""
	}
	elapsed := item.thinkFor
	if live {
		elapsed = m.liveElapsed()
	}
	var label string
	switch {
	case thinking && item.reasoningOpen:
		label = "▾ Thinking… " + formatElapsed(elapsed) + "  (ctrl+t to collapse)"
	case thinking:
		label = "▸ Thinking… " + formatElapsed(elapsed) + "  (ctrl+t to expand)"
	case item.reasoningOpen:
		label = "▾ Thought for " + formatElapsed(elapsed) + "  (ctrl+t to collapse)"
	default:
		label = "▸ Thought for " + formatElapsed(elapsed) + "  (ctrl+t to expand)"
	}
	if thinking {
		label = m.spinner.View() + " " + label
	}
	out := m.theme.note.Width(width).Render(label)
	if item.reasoningOpen && strings.TrimSpace(item.reasoning) != "" {
		out += "\n" + m.theme.note.Width(width).Render(strings.TrimSpace(item.reasoning))
	}
	return out
}

func formatElapsed(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d < time.Second {
		return "<1s"
	}
	d = d.Truncate(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	return fmt.Sprintf("%dm%02ds", int(d/time.Minute), int((d%time.Minute)/time.Second))
}

func (m *Model) boxed(text string) string {
	if m.width < 44 || m.height < 14 {
		return m.theme.text.Width(max(1, m.width)).Render(text)
	}
	inner := m.width - 4
	if inner < 8 {
		inner = m.width
	}
	return m.theme.panel.Width(inner).Render(text)
}

func (m *Model) layoutBody(bodyH int) {
	if bodyH < 1 {
		bodyH = 1
	}
	compact := m.compact()
	listH := bodyH - 2
	if m.pickerOn() && m.entry != nil {
		listH-- // the "Backend:" line above the list
	}
	if listH < 1 {
		listH = 1
	}
	m.list.SetSize(m.width, listH)
	m.list.SetShowStatusBar(!compact && listH > 6)
	m.list.SetShowPagination(!compact && listH > 6)
	inputW := m.width - 6
	if inputW < 1 {
		inputW = 1
	}
	m.input.Width = inputW
}

func (m *Model) layout() {
	// Kept so older call sites still resize widgets. View does the real fit.
	m.layoutBody(max(1, m.height-1))
}

func (m *Model) exact(s string, n int, keepBottom bool) string {
	if n < 1 {
		return ""
	}
	s = strings.TrimRight(s, "\n")
	var lines []string
	if s != "" {
		lines = strings.Split(s, "\n")
	}
	for i, line := range lines {
		lines[i] = m.clipWidth(line)
	}
	if len(lines) > n {
		if keepBottom {
			lines = lines[len(lines)-n:]
		} else {
			lines = lines[:n]
		}
	}
	for len(lines) < n {
		if keepBottom {
			lines = append([]string{""}, lines...)
		} else {
			lines = append(lines, "")
		}
	}
	return strings.Join(lines, "\n")
}

func (m *Model) clipWidth(s string) string {
	if m.width < 1 {
		return ""
	}
	if lipgloss.Width(s) <= m.width {
		return s
	}
	return ansi.Truncate(s, m.width, "")
}

// fitOneLine keeps the last hint (exit) and as many earlier hints as fit.
func fitOneLine(width int, parts []string) string {
	if width < 1 {
		width = 1
	}
	if len(parts) == 0 {
		return ""
	}
	exit := parts[len(parts)-1]
	if lipgloss.Width(exit) > width {
		return ansi.Truncate(exit, width, "")
	}
	prefix := ""
	for _, part := range parts[:len(parts)-1] {
		next := part
		if prefix != "" {
			next = prefix + " " + part
		}
		candidate := next + " " + exit
		if lipgloss.Width(candidate) > width {
			break
		}
		prefix = next
	}
	if prefix == "" {
		return exit
	}
	return prefix + " " + exit
}

func wrapParts(width int, sep string, parts []string) []string {
	if width < 1 {
		width = 1
	}
	var lines []string
	cur := ""
	for _, part := range parts {
		if lipgloss.Width(part) > width {
			part = ansi.Truncate(part, width, "")
		}
		if cur == "" {
			cur = part
			continue
		}
		next := cur + sep + part
		if lipgloss.Width(next) <= width {
			cur = next
			continue
		}
		lines = append(lines, cur)
		cur = part
	}
	if cur != "" {
		lines = append(lines, cur)
	}
	return lines
}

func lineCount(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}

func joinLines(parts ...string) string {
	return strings.Join(parts, "\n")
}

func nonEmpty(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
