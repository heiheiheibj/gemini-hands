// Package tui is the terminal setup screen built with Bubble Tea and Lip Gloss.
// It provides a home screen, a configuration form with validation, and a done screen after save-only.
package tui

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"golang.org/x/term"

	"github.com/luckfu/gemini-hands/internal/auth"
	"github.com/luckfu/gemini-hands/internal/config"
	"github.com/luckfu/gemini-hands/internal/i18n"
	"github.com/luckfu/gemini-hands/internal/setup"
)

const (
	scrHome = iota
	scrForm
	scrDone
)

// Model is the setup screen implementing tea.Model. Tests drive it with Key or Update and read View.
type Model struct {
	screens      []int
	existing     *config.Config
	language     string
	langIndex    int
	mode         int
	inputs       [4]textinput.Model
	focus        int
	button       int
	errText      string
	back         bool
	hold         int
	listenHost   string
	saved        *setup.Result
	done         bool
	result       *setup.Result
	width        int
	height       int
	scrollTop    int
	scrollManual bool
	renderer     *lipgloss.Renderer
	hitBoxes     []hitBox
}

// NewModel builds the initial setup TUI screen.
func NewModel(existing *config.Config, edit bool) *Model {
	r := lipgloss.DefaultRenderer()
	m := &Model{
		existing: existing,
		hold:     config.DefaultHold,
		language: i18n.Current(),
		renderer: r,
		inputs: [4]textinput.Model{
			newConfiguredInput(r, 16),
			newConfiguredInput(r, 512),
			newConfiguredInput(r, 1024),
			newConfiguredInput(r, 512),
		},
	}
	if existing != nil {
		if existing.HoldMs != 0 {
			m.hold = existing.HoldMs
		}
		m.listenHost = existing.ListenHost
		i18n.ApplyConfig(existing.Language)
		m.language = existing.Language
	}
	if m.language != "zh" {
		m.language = "en"
	}
	if existing == nil || edit {
		m.openForm(false)
	} else {
		m.screens = []int{scrHome}
		m.syncFocus()
	}
	return m
}

// Run draws the setup screen on a terminal and returns the saved result.
// A cancelled screen returns nil, nil.
func Run(existing *config.Config, edit bool, in io.Reader, out io.Writer) (*setup.Result, error) {
	file, ok := in.(*os.File)
	if !ok || !term.IsTerminal(int(file.Fd())) {
		return nil, fmt.Errorf("setup UI needs a terminal")
	}

	sizeFD := int(file.Fd())
	if outFile, ok := out.(*os.File); ok && term.IsTerminal(int(outFile.Fd())) {
		sizeFD = int(outFile.Fd())
	}

	m := NewModel(existing, edit)
	m.renderer = lipgloss.NewRenderer(out)
	for i := range m.inputs {
		m.inputs[i].PlaceholderStyle = m.renderer.NewStyle().Foreground(colorMuted)
		m.inputs[i].TextStyle = m.renderer.NewStyle()
	}
	w, h := readTermSize(sizeFD)
	m.SetSize(w, h)

	p := tea.NewProgram(
		m,
		tea.WithInput(file),
		tea.WithOutput(out),
		tea.WithAltScreen(),
		tea.WithMouseCellMotion(),
	)
	finalModel, err := p.Run()
	if err != nil {
		return nil, err
	}
	if finished, ok := finalModel.(*Model); ok {
		return finished.Result(), nil
	}
	return m.Result(), nil
}

func readTermSize(fd int) (int, int) {
	w, h, err := term.GetSize(fd)
	if err == nil && w > 0 && h > 0 {
		return w, h
	}
	return 80, 24
}

// Init implements tea.Model.
func (m *Model) Init() tea.Cmd {
	return nil
}

// Update implements tea.Model.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if m.done {
		return m, tea.Quit
	}
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.SetSize(msg.Width, msg.Height)
		return m, nil
	case tea.MouseMsg:
		return m.updateMouse(msg)
	case tea.KeyMsg:
		return m.updateKey(msg)
	default:
		return m, nil
	}
}

func (m *Model) updateKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if msg.Type == tea.KeyCtrlC {
		m.done = true
		m.result = nil
		return m, tea.Quit
	}
	switch m.top() {
	case scrHome:
		m.keyHome(msg)
	case scrDone:
		m.keyDone(msg)
	default:
		m.keyForm(msg)
	}
	if m.done {
		return m, tea.Quit
	}
	return m, nil
}

func (m *Model) updateMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if msg.Button == tea.MouseButtonWheelUp {
		m.scrollPage(-3)
		return m, nil
	}
	if msg.Button == tea.MouseButtonWheelDown {
		m.scrollPage(3)
		return m, nil
	}
	if msg.Action != tea.MouseActionPress || msg.Button != tea.MouseButtonLeft {
		return m, nil
	}
	if len(m.hitBoxes) == 0 {
		_, m.hitBoxes = m.renderScreen()
	}
	for _, box := range m.hitBoxes {
		if box.contains(msg.X, msg.Y) {
			return m.activateHit(box)
		}
	}
	return m, nil
}

func (m *Model) activateHit(box hitBox) (tea.Model, tea.Cmd) {
	m.scrollManual = false
	switch box.zone {
	case zoneLang:
		m.focus = 0
		m.setLanguageIndex(box.index)
		m.syncFocus()
	case zoneMode:
		m.focus = 1
		m.setModeIndex(box.index)
		m.syncFocus()
	case zoneField:
		if m.modeName() == "local" && box.index == 3 {
			return m, nil
		}
		m.focus = 2 + box.index
		m.syncFocus()
	case zoneButton:
		switch m.top() {
		case scrHome:
			m.button = box.index % 2
			m.activateHomeButton()
		case scrDone:
			m.button = box.index % 2
			m.finish(m.button == 0)
		default:
			m.focus = 6
			m.button = box.index % 3
			m.syncFocus()
			m.activateFormButton()
		}
	}
	if m.done {
		return m, tea.Quit
	}
	return m, nil
}

// SetSize updates the viewport width and height used by View.
// Non-positive dimensions reset that axis to automatic/unsized behavior.
func (m *Model) SetSize(width, height int) {
	if width < 0 {
		width = 0
	}
	if height < 0 {
		height = 0
	}
	m.width = width
	m.height = height
	m.scrollManual = false
}

// Size returns the configured viewport width and height.
func (m *Model) Size() (int, int) {
	return m.width, m.height
}

// Done reports that the screen has exited.
func (m *Model) Done() bool { return m.done }

// Result is nil when the user cancelled.
func (m *Model) Result() *setup.Result { return m.result }

// Key applies one key. Named keys are up, down, left, right, tab, shift+tab,
// enter, space, backspace, delete, home, end, pgup, pgdown, esc, and ctrl+c.
// Anything else is inserted into the focused field.
func (m *Model) Key(key string) {
	if m.done || key == "" {
		return
	}
	_, _ = m.Update(keyStringToMsg(key))
}

func keyStringToMsg(key string) tea.KeyMsg {
	switch key {
	case "ctrl+c":
		return tea.KeyMsg{Type: tea.KeyCtrlC}
	case "up":
		return tea.KeyMsg{Type: tea.KeyUp}
	case "down":
		return tea.KeyMsg{Type: tea.KeyDown}
	case "left":
		return tea.KeyMsg{Type: tea.KeyLeft}
	case "right":
		return tea.KeyMsg{Type: tea.KeyRight}
	case "tab":
		return tea.KeyMsg{Type: tea.KeyTab}
	case "shift+tab":
		return tea.KeyMsg{Type: tea.KeyShiftTab}
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "backspace":
		return tea.KeyMsg{Type: tea.KeyBackspace}
	case "delete":
		return tea.KeyMsg{Type: tea.KeyDelete}
	case "home":
		return tea.KeyMsg{Type: tea.KeyHome}
	case "end":
		return tea.KeyMsg{Type: tea.KeyEnd}
	case "pgup":
		return tea.KeyMsg{Type: tea.KeyPgUp}
	case "pgdown":
		return tea.KeyMsg{Type: tea.KeyPgDown}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	case "space", " ":
		return tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}}
	default:
		return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)}
	}
}

// View implements tea.Model and renders the current screen with the Python strings and widget order.
func (m *Model) View() string {
	view, boxes := m.renderScreen()
	m.hitBoxes = boxes
	return view
}

func (m *Model) renderScreen() (string, []hitBox) {
	switch m.top() {
	case scrHome:
		return m.renderHome()
	case scrDone:
		return m.renderDone()
	default:
		return m.renderForm()
	}
}

func (m *Model) keyHome(msg tea.KeyMsg) {
	switch msg.Type {
	case tea.KeyTab, tea.KeyRight, tea.KeyDown, tea.KeyShiftTab, tea.KeyLeft, tea.KeyUp:
		m.button = (m.button + 1) % 2
		m.scrollManual = false
	case tea.KeyPgUp:
		m.scrollPage(-5)
	case tea.KeyPgDown:
		m.scrollPage(5)
	case tea.KeyEnter, tea.KeySpace:
		m.activateHomeButton()
	case tea.KeyEsc:
		m.done = true
		m.result = nil
	}
}

func (m *Model) activateHomeButton() {
	if m.button == 0 {
		m.finishExisting(true)
		return
	}
	m.openForm(true)
}

func (m *Model) keyDone(msg tea.KeyMsg) {
	switch msg.Type {
	case tea.KeyTab, tea.KeyRight, tea.KeyDown, tea.KeyShiftTab, tea.KeyLeft, tea.KeyUp:
		m.button = (m.button + 1) % 2
		m.scrollManual = false
	case tea.KeyPgUp:
		m.scrollPage(-5)
	case tea.KeyPgDown:
		m.scrollPage(5)
	case tea.KeyEnter, tea.KeySpace:
		m.finish(m.button == 0)
	case tea.KeyEsc:
		m.finish(false)
	}
}

func (m *Model) keyForm(msg tea.KeyMsg) {
	switch msg.Type {
	case tea.KeyTab:
		m.move(1)
		return
	case tea.KeyShiftTab:
		m.move(-1)
		return
	case tea.KeyEsc:
		m.goBack()
		return
	case tea.KeyPgUp:
		m.scrollPage(-5)
		return
	case tea.KeyPgDown:
		m.scrollPage(5)
		return
	case tea.KeyUp:
		if m.focus <= 1 {
			m.nudge(-1)
			return
		}
		m.move(-1)
		return
	case tea.KeyDown:
		if m.focus <= 1 {
			m.nudge(1)
			return
		}
		m.move(1)
		return
	case tea.KeyLeft:
		if m.focus <= 1 {
			m.nudge(-1)
			return
		}
		if m.focus == 6 {
			m.button = (m.button + 2) % 3
			m.scrollManual = false
			return
		}
	case tea.KeyRight:
		if m.focus <= 1 {
			m.nudge(1)
			return
		}
		if m.focus == 6 {
			m.button = (m.button + 1) % 3
			m.scrollManual = false
			return
		}
	case tea.KeySpace:
		if m.focus <= 1 {
			m.nudge(1)
			return
		}
		if m.focus == 6 {
			m.activateFormButton()
			return
		}
		if len(msg.Runes) == 0 {
			msg = tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}}
		}
	case tea.KeyEnter:
		if m.focus == 6 {
			m.activateFormButton()
		}
		return
	}

	if slot := m.fieldIndex(); slot >= 0 {
		before := m.inputs[slot].Value()
		posBefore := m.inputs[slot].Position()
		updated, _ := m.inputs[slot].Update(msg)
		m.inputs[slot] = updated
		if updated.Value() != before {
			m.errText = ""
			m.scrollManual = false
		} else if updated.Position() != posBefore {
			m.scrollManual = false
		}
	}
}

func (m *Model) activateFormButton() {
	switch m.button {
	case 0:
		m.save(true)
	case 1:
		m.save(false)
	default:
		m.goBack()
	}
}

func (m *Model) scrollPage(delta int) {
	m.scrollManual = true
	m.scrollTop += delta
	if m.scrollTop < 0 {
		m.scrollTop = 0
	}
}

func (m *Model) openForm(back bool) {
	m.back = back
	m.errText = ""
	m.focus = 0
	m.button = 0
	m.language = "en"
	m.langIndex = 1
	m.mode = 0
	portVal := setup.DefaultPortText(m.existing)
	wsVal := setup.DefaultWorkspaceText(m.existing)
	extraVal := setup.DefaultWorkspacesText(m.existing)
	urlVal := ""
	if m.existing != nil {
		if m.existing.Language == "zh" {
			m.language = "zh"
			m.langIndex = 0
		}
		for i, mode := range setup.Modes {
			if mode == m.existing.Connect {
				m.mode = i
			}
		}
		urlVal = m.existing.PublicBaseURL
	}
	m.inputs[0].SetValue(portVal)
	m.inputs[0].CursorEnd()
	m.inputs[1].SetValue(wsVal)
	m.inputs[1].CursorEnd()
	m.inputs[2].SetValue(extraVal)
	m.inputs[2].CursorEnd()
	m.inputs[3].SetValue(urlVal)
	m.inputs[3].CursorEnd()

	m.scrollTop = 0
	m.scrollManual = false
	i18n.Set(m.language)
	m.syncPlaceholders()
	m.syncFocus()
	m.screens = append(m.screens, scrForm)
}

func (m *Model) goBack() {
	m.scrollTop = 0
	m.scrollManual = false
	if m.back && len(m.screens) > 1 {
		m.screens = m.screens[:len(m.screens)-1]
		m.button = 1
		m.errText = ""
		m.syncFocus()
		return
	}
	m.done = true
	m.result = nil
}

func (m *Model) save(start bool) {
	cfg, err := setup.FromFormMulti(
		m.modeName(),
		m.inputs[0].Value(),
		m.inputs[3].Value(),
		m.inputs[1].Value(),
		m.inputs[2].Value(),
		m.language,
		m.hold,
	)
	if err != nil {
		m.errText = err.Error()
		m.scrollManual = false
		return
	}
	cfg.ListenHost = m.listenHost
	path, err := config.Write(cfg)
	if err != nil {
		m.errText = err.Error()
		return
	}
	token, created, err := auth.EnsureOwnerToken()
	if err != nil {
		m.errText = err.Error()
		return
	}
	m.saved = &setup.Result{Config: cfg, Start: start, Created: created, Token: token, Path: path}
	m.errText = ""
	i18n.Set(m.language)
	if start {
		m.finish(true)
		return
	}
	m.button = 0
	m.scrollTop = 0
	m.scrollManual = false
	m.screens = append(m.screens, scrDone)
	m.syncFocus()
}

func (m *Model) finish(start bool) {
	if m.saved == nil {
		return
	}
	r := *m.saved
	r.Start = start
	m.result = &r
	m.done = true
}

func (m *Model) finishExisting(start bool) {
	token, err := auth.LoadOwnerToken()
	if err != nil {
		token = readOwnerToken()
	}
	m.result = &setup.Result{Config: *m.existing, Start: start, Token: token, Path: config.Path()}
	m.done = true
}

func (m *Model) syncFocus() {
	activeSlot := m.fieldIndex()
	if m.top() != scrForm {
		activeSlot = -1
	}
	for i := range m.inputs {
		if i == activeSlot {
			_ = m.inputs[i].Focus()
		} else {
			m.inputs[i].Blur()
		}
	}
}

func (m *Model) syncPlaceholders() {
	m.inputs[1].Placeholder = i18n.TLang(m.language, "form.workspace_placeholder", nil)
	m.inputs[2].Placeholder = i18n.TLang(m.language, "form.workspaces_placeholder", nil)
	m.inputs[3].Placeholder = setup.URLPlaceholder(m.modeName(), m.language)
}

func (m *Model) headerLines(title string, contentWidth int) []string {
	r := ensureRenderer(m.renderer)
	titleStyle := r.NewStyle().Bold(true).Foreground(colorAccent)
	header := styleLines(wrapPlain(title, contentWidth), titleStyle)
	if m.height == 0 || m.height >= 20 {
		hintText := "Tab/↑↓ move · ←→/Space select · Enter confirm · Esc quit · Mouse"
		if m.language == "zh" {
			hintText = "Tab/↑↓ 移动 · ←→/空格 选择 · Enter 确认 · Esc 退出 · 支持鼠标"
		}
		header = append(header, styleLines(wrapPlain(hintText, contentWidth), r.NewStyle().Foreground(colorMuted))...)
	}
	return header
}

func (m *Model) renderHome() (string, []hitBox) {
	lang := m.existing.Language
	r := ensureRenderer(m.renderer)
	_, contentWidth := layoutMetrics(m.width)

	header := m.headerLines("Gemini Hands", contentWidth)

	summaryText := strings.Join(setup.ClientLines(*m.existing), "\n")
	var body []string
	body = append(body, strings.Split(renderCard(r, summaryText, contentWidth, colorAccent, m.height == 0 || m.height >= 26), "\n")...)
	body = append(body, "")
	body = append(body, styleLines(wrapPlain(i18n.TLang(lang, "cli.password_label", map[string]any{"token": readOwnerToken()}), contentWidth), r.NewStyle().Bold(true))...)
	body = append(body, "")
	body = append(body, styleLines(wrapPlain(i18n.TLang(lang, "home.hint", nil), contentWidth), r.NewStyle().Foreground(colorMuted))...)

	footer, footerHits := renderButtons(r, []buttonSpec{
		{label: i18n.TLang(lang, "home.start", nil), focused: m.button == 0, primary: true},
		{label: i18n.TLang(lang, "home.edit", nil), focused: m.button == 1, primary: false},
	}, contentWidth)

	return composeScreenWithHits(r, m.width, m.height, header, body, footer, &m.scrollTop, 0, len(body), m.scrollManual, nil, footerHits)
}

func (m *Model) renderDone() (string, []hitBox) {
	lang := m.saved.Config.Language
	r := ensureRenderer(m.renderer)
	_, contentWidth := layoutMetrics(m.width)

	header := styleLines(wrapPlain("Gemini Hands", contentWidth), r.NewStyle().Bold(true).Foreground(colorSelected))

	lines := []string{
		i18n.TLang(lang, "cli.written", map[string]any{"path": m.saved.Path}),
	}
	lines = append(lines, setup.ClientLines(m.saved.Config)...)
	lines = append(lines,
		i18n.TLang(lang, "cli.password_label", map[string]any{"token": m.saved.Token}),
		i18n.TLang(lang, "cli.password_hint", nil),
	)

	body := strings.Split(renderCard(r, strings.Join(lines, "\n"), contentWidth, colorSelected, m.height == 0 || m.height >= 26), "\n")
	footer, footerHits := renderButtons(r, []buttonSpec{
		{label: i18n.TLang(lang, "done.start", nil), focused: m.button == 0, primary: true},
		{label: i18n.TLang(lang, "done.done", nil), focused: m.button == 1, primary: false},
	}, contentWidth)

	return composeScreenWithHits(r, m.width, m.height, header, body, footer, &m.scrollTop, 0, len(body), m.scrollManual, nil, footerHits)
}

func (m *Model) renderForm() (string, []hitBox) {
	lang := m.language
	r := ensureRenderer(m.renderer)
	remote := m.modeName() != "local"
	_, contentWidth := layoutMetrics(m.width)

	header := m.headerLines(i18n.TLang(lang, "form.title", nil), contentWidth)
	labelStyle := r.NewStyle().Bold(true)
	mutedStyle := r.NewStyle().Foreground(colorMuted)
	errStyle := r.NewStyle().Bold(true).Foreground(colorError)

	var body []string
	var secStart [7]int
	var secEnd [7]int
	var bodyHits []bodyHit

	appendHits := func(offset int, hits []bodyHit) {
		for _, h := range hits {
			h.y0 += offset
			h.y1 += offset
			bodyHits = append(bodyHits, h)
		}
	}

	secStart[0] = len(body)
	body = append(body, styleLines(wrapPlain("语言 / Language", contentWidth), labelStyle)...)
	langOffset := len(body)
	langRows, langHits := renderRadioGroup(r, []string{"中文", "English"}, m.langIndex, m.focus == 0, contentWidth, zoneLang)
	body = append(body, langRows...)
	appendHits(langOffset, langHits)
	secEnd[0] = len(body)
	body = append(body, "")

	secStart[1] = len(body)
	body = append(body, styleLines(wrapPlain(i18n.TLang(lang, "form.connect", nil), contentWidth), labelStyle)...)
	modeLabels := make([]string, 0, len(setup.Modes))
	for _, item := range setup.ModeLabels(lang) {
		modeLabels = append(modeLabels, item[1])
	}
	modeOffset := len(body)
	modeRows, modeHits := renderRadioGroup(r, modeLabels, m.mode, m.focus == 1, contentWidth, zoneMode)
	body = append(body, modeRows...)
	appendHits(modeOffset, modeHits)
	secEnd[1] = len(body)
	body = append(body, "")

	secStart[2] = len(body)
	body = append(body, styleLines(wrapPlain(i18n.TLang(lang, "form.port", nil), contentWidth), labelStyle)...)
	portStart := len(body)
	body = append(body, strings.Split(renderInputBox(r, m.inputs[0], m.focus == 2, contentWidth), "\n")...)
	bodyHits = append(bodyHits, bodyHit{zone: zoneField, index: 0, y0: portStart, y1: len(body)})
	secEnd[2] = len(body)

	secStart[3] = len(body)
	body = append(body, styleLines(wrapPlain(i18n.TLang(lang, "form.workspace", nil), contentWidth), labelStyle)...)
	wsStart := len(body)
	body = append(body, strings.Split(renderInputBox(r, m.inputs[1], m.focus == 3, contentWidth), "\n")...)
	bodyHits = append(bodyHits, bodyHit{zone: zoneField, index: 1, y0: wsStart, y1: len(body)})
	secEnd[3] = len(body)

	secStart[4] = len(body)
	body = append(body, styleLines(wrapPlain(i18n.TLang(lang, "form.workspaces", nil), contentWidth), labelStyle)...)
	extraStart := len(body)
	body = append(body, strings.Split(renderInputBox(r, m.inputs[2], m.focus == 4, contentWidth), "\n")...)
	bodyHits = append(bodyHits, bodyHit{zone: zoneField, index: 2, y0: extraStart, y1: len(body)})
	secEnd[4] = len(body)
	body = append(body, "")
	body = append(body, styleLines(wrapPlain(m.guide(), contentWidth), mutedStyle)...)

	if remote {
		body = append(body, "")
		secStart[5] = len(body)
		body = append(body, styleLines(wrapPlain(setup.URLLabel(m.modeName(), lang), contentWidth), labelStyle)...)
		urlStart := len(body)
		body = append(body, strings.Split(renderInputBox(r, m.inputs[3], m.focus == 5, contentWidth), "\n")...)
		bodyHits = append(bodyHits, bodyHit{zone: zoneField, index: 3, y0: urlStart, y1: len(body)})
		secEnd[5] = len(body)
	}

	body = append(body, "")
	previewStart := len(body)
	previewText := setup.PreviewMulti(m.modeName(), m.inputs[0].Value(), m.inputs[3].Value(), m.inputs[1].Value(), m.inputs[2].Value(), lang)
	body = append(body, strings.Split(renderCard(r, previewText, contentWidth, colorAccent, m.height == 0 || m.height >= 28), "\n")...)
	if m.errText != "" {
		errStart := len(body)
		body = append(body, styleLines(wrapPlain(m.errText, contentWidth), errStyle)...)
		secStart[6] = errStart
		secEnd[6] = len(body)
	} else {
		secStart[6] = previewStart
		secEnd[6] = len(body)
	}

	backLabel := i18n.TLang(lang, "form.cancel", nil)
	if m.back {
		backLabel = i18n.TLang(lang, "form.back", nil)
	}
	footer, footerHits := renderButtons(r, []buttonSpec{
		{label: i18n.TLang(lang, "form.save_start", nil), focused: m.focus == 6 && m.button == 0, primary: true},
		{label: i18n.TLang(lang, "form.save", nil), focused: m.focus == 6 && m.button == 1, primary: false},
		{label: backLabel, focused: m.focus == 6 && m.button == 2, primary: false},
	}, contentWidth)

	focusIdx := m.focus
	if focusIdx < 0 || focusIdx >= len(secStart) {
		focusIdx = 0
	}
	return composeScreenWithHits(r, m.width, m.height, header, body, footer, &m.scrollTop, secStart[focusIdx], secEnd[focusIdx], m.scrollManual, bodyHits, footerHits)
}

func (m *Model) guide() string {
	port := config.DefaultPort
	if n, err := strconv.Atoi(strings.TrimSpace(m.inputs[0].Value())); err == nil {
		port = n
	}
	return setup.ModeGuide(m.modeName(), port, m.language)
}

func (m *Model) modeName() string {
	if m.mode < 0 || m.mode >= len(setup.Modes) {
		return "local"
	}
	return setup.Modes[m.mode]
}

func (m *Model) focuses() []int {
	items := []int{0, 1, 2, 3, 4}
	if m.modeName() != "local" {
		items = append(items, 5)
	}
	return append(items, 6)
}

func (m *Model) move(delta int) {
	items := m.focuses()
	at := 0
	for i, item := range items {
		if item == m.focus {
			at = i
		}
	}
	at += delta
	if at < 0 {
		at = len(items) - 1
	}
	if at >= len(items) {
		at = 0
	}
	m.focus = items[at]
	m.scrollManual = false
	m.syncFocus()
}

func (m *Model) nudge(delta int) {
	m.scrollManual = false
	if m.focus == 0 {
		m.setLanguageIndex(m.langIndex + delta)
		return
	}
	m.setModeIndex(m.mode + delta)
}

func (m *Model) setLanguageIndex(idx int) {
	if idx < 0 {
		idx = 1
	}
	if idx > 1 {
		idx = 0
	}
	m.langIndex = idx
	if m.langIndex == 0 {
		m.language = "zh"
	} else {
		m.language = "en"
	}
	i18n.Set(m.language)
	m.syncPlaceholders()
}

func (m *Model) setModeIndex(idx int) {
	if idx < 0 {
		idx = len(setup.Modes) - 1
	}
	if idx >= len(setup.Modes) {
		idx = 0
	}
	m.mode = idx
	if m.modeName() == "local" && m.focus == 5 {
		m.focus = 4
	}
	m.syncPlaceholders()
	m.syncFocus()
}

func (m *Model) fieldIndex() int {
	switch m.focus {
	case 2:
		return 0
	case 3:
		return 1
	case 4:
		return 2
	case 5:
		return 3
	default:
		return -1
	}
}

func (m *Model) top() int {
	if len(m.screens) == 0 {
		return scrForm
	}
	return m.screens[len(m.screens)-1]
}

func readOwnerToken() string {
	data, err := os.ReadFile(filepath.Join(config.Dir(), "auth.json"))
	if err != nil {
		return ""
	}
	var raw map[string]any
	if json.Unmarshal(data, &raw) != nil {
		return ""
	}
	token, _ := raw["ownerToken"].(string)
	return strings.TrimSpace(token)
}
