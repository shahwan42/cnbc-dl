// tui.go — Bubbletea picker for selecting which courses to download.
package main

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// pickBrowser shows a single-select picker for chromium browsers installed on
// the system and returns the chosen executable path. Empty string + nil
// error = user quit without picking.
func pickBrowser(candidates []browserCandidate) (string, error) {
	if len(candidates) == 0 {
		return "", fmt.Errorf("no browsers to choose from")
	}
	m := newBrowserPickerModel(candidates)
	final, err := tea.NewProgram(m).Run()
	if err != nil {
		return "", err
	}
	res, ok := final.(browserPickerModel)
	if !ok || res.quit || !res.confirmed {
		return "", nil
	}
	return candidates[res.cursor].Path, nil
}

type browserPickerModel struct {
	candidates []browserCandidate
	cursor     int
	confirmed  bool
	quit       bool
}

func newBrowserPickerModel(cs []browserCandidate) browserPickerModel {
	return browserPickerModel{candidates: cs}
}

func (m browserPickerModel) Init() tea.Cmd { return nil }

func (m browserPickerModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyMsg); ok {
		switch km.String() {
		case "ctrl+c", "q", "esc":
			m.quit = true
			return m, tea.Quit
		case "up", "k":
			if m.cursor > 0 {
				m.cursor--
			}
		case "down", "j":
			if m.cursor < len(m.candidates)-1 {
				m.cursor++
			}
		case "enter", " ":
			m.confirmed = true
			return m, tea.Quit
		}
	}
	return m, nil
}

func (m browserPickerModel) View() string {
	if m.confirmed || m.quit {
		return ""
	}
	var b strings.Builder
	b.WriteString(styleHeader.Render("cnbc-dl — multiple browsers installed. Pick one:"))
	b.WriteString("\n\n")
	for i, c := range m.candidates {
		cursor := "  "
		line := fmt.Sprintf("%-16s  %s", c.Name, c.Path)
		if i == m.cursor {
			cursor = "▶ "
			line = styleSelected.Render(line)
		}
		b.WriteString(cursor)
		b.WriteString(line)
		b.WriteString("\n")
	}
	b.WriteString("\n")
	b.WriteString(styleHelp.Render("↑/↓ move  Enter select  q quit"))
	return b.String()
}

// pickCourses shows an interactive picker and returns the courses the user
// confirmed with Enter. A nil result + nil error means the user quit.
func pickCourses(courses []Course) ([]Course, error) {
	if len(courses) == 0 {
		return nil, fmt.Errorf("no courses to choose from")
	}
	m := newPickerModel(courses)
	p := tea.NewProgram(m)
	final, err := p.Run()
	if err != nil {
		return nil, err
	}
	res, ok := final.(pickerModel)
	if !ok || res.quit {
		return nil, nil
	}
	if !res.confirmed {
		return nil, nil
	}
	out := make([]Course, 0, len(res.courses))
	for i, c := range res.courses {
		if res.checked[i] && c.Downloadable {
			out = append(out, c)
		}
	}
	return out, nil
}

type pickerModel struct {
	courses   []Course
	checked   []bool
	cursor    int
	confirmed bool
	quit      bool
	width     int
}

var (
	styleHeader    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("39"))
	styleSelected  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("219"))
	styleCheckOK   = lipgloss.NewStyle().Foreground(lipgloss.Color("46"))
	styleLocked    = lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	styleLockedTag = lipgloss.NewStyle().Foreground(lipgloss.Color("203"))
	styleHelp      = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	styleCount     = lipgloss.NewStyle().Foreground(lipgloss.Color("250"))
)

func newPickerModel(cs []Course) pickerModel {
	m := pickerModel{
		courses: cs,
		checked: make([]bool, len(cs)),
	}
	// Move cursor to the first downloadable course if any are locked at top.
	for i, c := range cs {
		if c.Downloadable {
			m.cursor = i
			break
		}
	}
	return m
}

func (m pickerModel) Init() tea.Cmd { return nil }

func (m pickerModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
	case tea.KeyMsg:
		switch msg.String() {
		case "ctrl+c", "q":
			m.quit = true
			return m, tea.Quit
		case "up", "k":
			if m.cursor > 0 {
				m.cursor--
			}
		case "down", "j":
			if m.cursor < len(m.courses)-1 {
				m.cursor++
			}
		case "home", "g":
			m.cursor = 0
		case "end", "G":
			m.cursor = len(m.courses) - 1
		case " ":
			// Locked rows can't be toggled — focus moves past them silently.
			if m.courses[m.cursor].Downloadable {
				m.checked[m.cursor] = !m.checked[m.cursor]
			}
		case "a":
			// Toggle all downloadable.
			anyUnchecked := false
			for i, c := range m.courses {
				if c.Downloadable && !m.checked[i] {
					anyUnchecked = true
					break
				}
			}
			for i, c := range m.courses {
				if c.Downloadable {
					m.checked[i] = anyUnchecked
				}
			}
		case "enter":
			m.confirmed = true
			return m, tea.Quit
		}
	}
	return m, nil
}

func (m pickerModel) View() string {
	if m.confirmed || m.quit {
		return ""
	}

	var downloadable, selected int
	for i, c := range m.courses {
		if c.Downloadable {
			downloadable++
		}
		if m.checked[i] {
			selected++
		}
	}

	var b strings.Builder
	header := fmt.Sprintf("cnbc-dl — %d courses (%d downloadable). Select with Space, Enter to download.",
		len(m.courses), downloadable)
	b.WriteString(styleHeader.Render(header))
	b.WriteString("\n")
	b.WriteString(styleCount.Render(fmt.Sprintf("Selected: %d", selected)))
	b.WriteString("\n\n")

	for i, c := range m.courses {
		cursor := "  "
		if i == m.cursor {
			cursor = "▶ "
		}

		box := "[ ]"
		if m.checked[i] {
			box = "[x]"
		}
		if !c.Downloadable {
			box = "[-]"
		}

		title := c.Title
		var flag string
		if c.Downloadable {
			flag = styleCheckOK.Render("✓ downloadable")
		} else {
			flag = styleLockedTag.Render("✗ locked")
		}

		line := fmt.Sprintf("%s%s %-40s  %s", cursor, box, padOrTrunc(title, 40), flag)
		if !c.Downloadable {
			line = styleLocked.Render(line)
		} else if i == m.cursor {
			line = styleSelected.Render(line)
		}

		b.WriteString(line)
		b.WriteString("\n")
	}

	b.WriteString("\n")
	b.WriteString(styleHelp.Render("Space: toggle  a: toggle all  Enter: download  q: quit"))
	return b.String()
}

func padOrTrunc(s string, n int) string {
	if len(s) >= n {
		if n <= 1 {
			return s[:n]
		}
		return s[:n-1] + "…"
	}
	return s + strings.Repeat(" ", n-len(s))
}
