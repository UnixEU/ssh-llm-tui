package ui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func (m *Model) openErrDetail() (tea.Model, tea.Cmd) {
	if !m.hasErrDetail() {
		return m, nil
	}
	if m.screen != screenErrDetail {
		m.errFrom = m.screen
		m.errTop = 0
		m.screen = screenErrDetail
	}
	return m, nil
}

func (m *Model) closeErrDetail() (tea.Model, tea.Cmd) {
	m.screen = m.errFrom
	if m.screen == screenErrDetail {
		m.screen = screenModels
	}
	m.errTop = 0
	if m.screen == screenChat {
		m.syncTranscript(true)
		return m, m.input.Focus()
	}
	return m, nil
}

func (m *Model) onErrDetailKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "q", "e":
		return m.closeErrDetail()
	case "up", "k":
		if m.errTop > 0 {
			m.errTop--
		}
	case "down", "j":
		m.errTop++
		m.clampErrTop()
	case "pgup", "ctrl+u":
		m.errTop -= scrollStep(m.errRows())
		if m.errTop < 0 {
			m.errTop = 0
		}
	case "pgdown", "ctrl+d":
		m.errTop += scrollStep(m.errRows())
		m.clampErrTop()
	case "home", "g":
		m.errTop = 0
	case "end", "G":
		m.errTop = len(m.errDetailLines())
		m.clampErrTop()
	}
	return m, nil
}

func (m *Model) errRows() int {
	rows := m.height - 8
	if rows < 3 {
		rows = 3
	}
	return rows
}

func (m *Model) errDetailLines() []string {
	text := strings.ReplaceAll(m.errDetail, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	width := m.width - 8
	if width < 20 {
		width = max(8, m.width-2)
	}
	var out []string
	for _, line := range strings.Split(text, "\n") {
		wrapped := wrapErrorLine(line, width)
		if len(wrapped) == 0 {
			out = append(out, "")
			continue
		}
		out = append(out, wrapped...)
	}
	return out
}

func (m *Model) clampErrTop() {
	lines := m.errDetailLines()
	rows := m.errRows()
	maxTop := len(lines) - rows
	if maxTop < 0 {
		maxTop = 0
	}
	if m.errTop > maxTop {
		m.errTop = maxTop
	}
	if m.errTop < 0 {
		m.errTop = 0
	}
}

func (m *Model) viewErrDetail() string {
	m.clampErrTop()
	lines := m.errDetailLines()
	rows := m.errRows()
	end := m.errTop + rows
	if end > len(lines) {
		end = len(lines)
	}
	visible := ""
	if m.errTop < end {
		visible = strings.Join(lines[m.errTop:end], "\n")
	}
	more := ""
	if len(lines) > rows {
		last := m.errTop + rows
		if last > len(lines) {
			last = len(lines)
		}
		more = m.theme.muted.Render(fmt.Sprintf("Lines %d–%d of %d", m.errTop+1, last, len(lines)))
	}
	hint := m.theme.muted.Render("The text is the complete error, for reading and copy. esc goes back.")
	return joinLines(m.headerBlock("Full error", "v"+m.version), "", m.boxed(visible), more, hint)
}

func (m *Model) errHelp(short bool) []string {
	if short {
		return []string{"↑/↓", "esc", "ctrl+q"}
	}
	return []string{"↑/↓ scroll", "esc back", "ctrl+q exit"}
}

// wrapErrorLine wraps s to width cells, breaking long tokens rather than
// dropping them.
func wrapErrorLine(s string, width int) []string {
	if width < 1 {
		width = 1
	}
	s = strings.TrimRight(s, "\r")
	if s == "" {
		return []string{""}
	}
	if lipgloss.Width(s) <= width {
		return []string{s}
	}
	var out []string
	var cur strings.Builder
	curW := 0
	for _, r := range s {
		w := 1
		if r == '\t' {
			w = 4
		}
		if curW+w > width && cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
			curW = 0
		}
		cur.WriteRune(r)
		curW += w
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}
