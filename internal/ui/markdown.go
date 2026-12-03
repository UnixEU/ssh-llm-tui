package ui

import (
	"strings"

	"github.com/charmbracelet/glamour"
	glamouransi "github.com/charmbracelet/glamour/ansi"
	"github.com/charmbracelet/glamour/styles"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
)

type mdEntry struct {
	width int
	out   string
}

// renderAssistantMarkdown renders finished assistant text with a fixed dark
// style. The color profile is set explicitly so glamour does not query the
// terminal background (that OSC request breaks over SSH).
func (m *Model) renderAssistantMarkdown(src string, width int) string {
	if width < 1 {
		width = 1
	}
	src = strings.TrimRight(src, "\n")
	if src == "" {
		return ""
	}
	if m.mdCache == nil {
		m.mdCache = map[string]mdEntry{}
	}
	if hit, ok := m.mdCache[src]; ok && hit.width == width {
		return hit.out
	}
	out := m.markdownPlain(src, width)
	if rendered, err := m.glamourRender(src, width); err == nil && strings.TrimSpace(rendered) != "" {
		out = clipMarkdown(rendered, width)
	}
	m.mdCache[src] = mdEntry{width: width, out: out}
	return out
}

func (m *Model) glamourRender(src string, width int) (string, error) {
	if m.mdByWidth == nil {
		m.mdByWidth = map[int]*glamour.TermRenderer{}
	}
	r := m.mdByWidth[width]
	if r == nil {
		var err error
		wrap := width
		if wrap < 8 {
			wrap = 8
		}
		r, err = glamour.NewTermRenderer(
			glamour.WithStyles(chatMarkdownStyle()),
			glamour.WithWordWrap(wrap),
			glamour.WithColorProfile(termenv.ANSI256),
			glamour.WithTableWrap(true),
		)
		if err != nil {
			return "", err
		}
		m.mdByWidth[width] = r
	}
	out, err := r.Render(src)
	if err != nil {
		return "", err
	}
	return strings.Trim(out, "\n"), nil
}

// chatMarkdownStyle is the dark style with no left margin. Glamour's
// built-in dark style indents the document by two columns and a code
// block by two more. Those spaces are characters, so copying a reply
// pastes them in front of every line. Indentation that belongs to the
// reply, such as nested YAML, is left as the model wrote it.
func chatMarkdownStyle() glamouransi.StyleConfig {
	style := styles.DarkStyleConfig
	none := uint(0)
	style.Document.Margin = &none
	style.CodeBlock.Margin = &none
	// The H1 badge pads the heading with a space on each side.
	style.H1.Prefix = ""
	style.H1.Suffix = ""
	return style
}

func (m *Model) markdownPlain(src string, width int) string {
	return m.theme.assistant.Width(width).Render(src)
}

func clipMarkdown(s string, width int) string {
	if width < 1 {
		return ""
	}
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if lipgloss.Width(line) > width {
			line = ansi.Truncate(line, width, "…")
		}
		// The style pads every line out to the chat width. Those spaces
		// copy along with the text, so drop only the trailing ones.
		lines[i] = trimTrailingCells(line)
	}
	return strings.Join(lines, "\n")
}

func trimTrailingCells(line string) string {
	plain := ansi.Strip(line)
	trimmed := strings.TrimRight(plain, " ")
	if trimmed == plain {
		return line
	}
	if trimmed == "" {
		return ""
	}
	return ansi.Truncate(line, ansi.StringWidth(trimmed), "")
}
