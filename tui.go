package main

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

const maxOutputLines = 500

type lineMsg string

type doneMsg struct{ err error }

type mode int

const (
	modeNormal mode = iota
	modeInsert
	modePassword
)

type model struct {
	cfg *Config
	dir int

	mode     mode
	inputs   [2]textinput.Model // 0: source, 1: target
	pwInput  textinput.Model
	focus    int
	editing  int // entry index being edited, -1 when adding
	pendingD bool

	running  bool
	proc     *exec.Cmd
	events   chan tea.Msg
	queue    []int  // entry indices still to sync
	password string // held only while the queue is being worked off

	output   []string
	viewport viewport.Model
	ready    bool

	curFile      int    // index in output of the current file's line, -1 none
	curName      string // name of the file currently transferring
	overallDone  int    // files checked so far (from rsync's to-chk)
	overallTotal int

	status string
}

var (
	titleStyle    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12"))
	selectedStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("10")).Bold(true)
	dimStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	errStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
	okStyle       = lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
	borderStyle   = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).Padding(0, 1)
)

func newModel(cfg *Config) model {
	m := model{
		cfg:     cfg,
		events:  make(chan tea.Msg, 64),
		status:  "ready",
		curFile: -1,
	}
	for i := range m.inputs {
		ti := textinput.New()
		ti.CharLimit = 256
		ti.SetWidth(48)
		m.inputs[i] = ti
	}
	m.inputs[0].Placeholder = "/doc/opencode/mediaplayer/mediaplayer"
	m.inputs[1].Placeholder = "/tool/"

	m.pwInput = textinput.New()
	m.pwInput.EchoMode = textinput.EchoPassword
	m.pwInput.EchoCharacter = '•'
	m.pwInput.CharLimit = 256
	m.pwInput.SetWidth(48)
	m.pwInput.Placeholder = "empty = key auth"
	return m
}

func (m model) Init() tea.Cmd {
	return nil
}

// listen waits for the next message from the running rsync process.
func (m model) listen() tea.Cmd {
	return func() tea.Msg { return <-m.events }
}

// buildArgs copies the selected entry's source recursively into its target
// path. A source ending in "/" copies the directory's contents without
// creating the directory itself on the remote (rsync trailing-slash
// semantics); otherwise the named file or directory is copied as-is into
// the target path.
func (m *model) buildArgs() []string {
	e := m.cfg.Entries[m.dir]
	src := filepath.Join(m.cfg.SourceRoot, e.Source)
	if strings.HasSuffix(e.Source, "/") {
		src += "/"
	}
	dst := m.cfg.Target + ":" + filepath.Join(m.cfg.DestRoot, e.Target) + "/"
	return []string{"-a", "--progress", src, dst}
}

// scanRsync splits on \n and \r so rsync progress updates (which use bare
// carriage returns) arrive as separate lines.
func scanRsync(data []byte, atEOF bool) (int, []byte, error) {
	if atEOF && len(data) == 0 {
		return 0, nil, nil
	}
	if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
		return i + 1, data[:i], nil
	}
	if atEOF {
		return len(data), data, nil
	}
	return 0, nil, nil
}

// writeAskpass writes a temporary SSH_ASKPASS helper that prints the
// password ssh asks for. The password itself travels via the environment,
// never through the script file or the command line.
func writeAskpass() (string, error) {
	f, err := os.CreateTemp("", "rsynctool-askpass-*")
	if err != nil {
		return "", err
	}
	if _, err := f.WriteString("#!/bin/sh\nprintf '%s\\n' \"$RSYNCTOOL_PW\"\n"); err != nil {
		f.Close()
		os.Remove(f.Name())
		return "", err
	}
	if err := f.Chmod(0o700); err != nil {
		f.Close()
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), f.Close()
}

// startNext syncs the next queued entry; the password is dropped once the
// queue is empty.
func (m *model) startNext() tea.Cmd {
	if len(m.queue) == 0 {
		m.password = ""
		return nil
	}
	m.dir = m.queue[0]
	m.queue = m.queue[1:]
	return m.startRsync(m.password)
}

func (m *model) startRsync(password string) tea.Cmd {
	args := m.buildArgs()
	cmd := exec.Command(m.cfg.RsyncPath, args...)

	var askpass string
	if password != "" {
		var err error
		askpass, err = writeAskpass()
		if err != nil {
			m.status = errStyle.Render("askpass helper: " + err.Error())
			return nil
		}
		cmd.Env = append(os.Environ(),
			"SSH_ASKPASS="+askpass,
			"SSH_ASKPASS_REQUIRE=force",
			"RSYNCTOOL_PW="+password,
		)
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		m.status = "error: " + err.Error()
		return nil
	}
	cmd.Stderr = cmd.Stdout // interleave stderr with stdout

	if err := cmd.Start(); err != nil {
		if askpass != "" {
			os.Remove(askpass)
		}
		m.status = "error: " + err.Error()
		return nil
	}

	m.proc = cmd
	m.running = true
	m.curFile = -1
	m.overallDone, m.overallTotal = 0, 0
	m.appendOutput("$ " + m.cfg.RsyncPath + " " + strings.Join(args, " "))
	m.status = "running..."

	events := m.events
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Split(scanRsync)
		for scanner.Scan() {
			if line := strings.TrimRight(scanner.Text(), " "); line != "" {
				events <- lineMsg(line)
			}
		}
		err := cmd.Wait()
		if askpass != "" {
			os.Remove(askpass)
		}
		events <- doneMsg{err: err}
	}()

	return m.listen()
}

// progressInfo is one parsed rsync --progress line: bytes so far and percent
// for the current file, plus the overall checked/total counts when present.
type progressInfo struct {
	bytes    int64
	pct      int
	chkDone  int
	chkTotal int
}

// parseProgress recognizes rsync per-file progress lines, e.g.
// "  1,234,567  45%  1.20MB/s  0:00:01 (xfr#3, to-chk=5/123)".
func parseProgress(line string) (progressInfo, bool) {
	if !strings.HasPrefix(line, " ") {
		return progressInfo{}, false
	}
	fields := strings.Fields(line)
	if len(fields) < 2 || !strings.HasSuffix(fields[1], "%") {
		return progressInfo{}, false
	}
	var pi progressInfo
	pi.bytes, _ = strconv.ParseInt(strings.ReplaceAll(fields[0], ",", ""), 10, 64)
	pi.pct, _ = strconv.Atoi(strings.TrimSuffix(fields[1], "%"))
	for _, f := range fields {
		if strings.HasPrefix(f, "to-chk=") || strings.HasPrefix(f, "ir-chk=") {
			v := strings.TrimSuffix(f[len("to-chk="):], ")")
			if i := strings.IndexByte(v, '/'); i > 0 {
				rem, _ := strconv.Atoi(v[:i])
				tot, _ := strconv.Atoi(v[i+1:])
				pi.chkDone, pi.chkTotal = tot-rem, tot
			}
		}
	}
	return pi, true
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

func progressBar(pct, width int) string {
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	filled := pct * width / 100
	return strings.Repeat("█", filled) + strings.Repeat("░", width-filled)
}

func fileLine(name string, bytes int64, pct int) string {
	return fmt.Sprintf("%s  %s  %s %3d%%", name, humanSize(bytes), progressBar(pct, 10), pct)
}

// isInfoLine reports whether an rsync output line is informational rather
// than a transferred file name.
func isInfoLine(line string) bool {
	return strings.HasPrefix(line, "$ ") ||
		strings.HasPrefix(line, " ") ||
		strings.HasPrefix(line, "sending incremental") ||
		strings.HasPrefix(line, "building file list") ||
		strings.HasPrefix(line, "created directory") ||
		strings.HasPrefix(line, "sent ") ||
		strings.HasPrefix(line, "total size") ||
		strings.HasPrefix(line, "rsync:") ||
		strings.HasPrefix(line, "rsync error") ||
		strings.HasSuffix(line, "/") // directories
}

func (m *model) refreshViewport() {
	m.viewport.SetContent(strings.Join(m.output, "\n"))
	m.viewport.GotoBottom()
}

func (m *model) appendOutput(line string) {
	m.output = append(m.output, line)
	if over := len(m.output) - maxOutputLines; over > 0 {
		m.output = m.output[over:]
		if m.curFile >= 0 {
			m.curFile -= over
			if m.curFile < 0 {
				m.curFile = -1
			}
		}
	}
	m.refreshViewport()
}

// ingestLine turns raw rsync output into the log: each transferred file gets
// one line (filename, size, bar) that progress updates rewrite in place;
// to-chk counts feed the overall progress bar.
func (m *model) ingestLine(line string) {
	if pi, ok := parseProgress(line); ok {
		if pi.chkTotal > 0 {
			m.overallDone, m.overallTotal = pi.chkDone, pi.chkTotal
		}
		if m.curFile >= 0 {
			m.output[m.curFile] = fileLine(m.curName, pi.bytes, pi.pct)
			m.refreshViewport()
		}
		return
	}
	if isInfoLine(line) {
		m.appendOutput(line)
		return
	}
	m.curName = line
	m.appendOutput(fileLine(line, 0, 0))
	m.curFile = len(m.output) - 1
}

// enterPassword opens the ssh password dialog shown before a sync starts.
func (m *model) enterPassword() {
	m.mode = modePassword
	m.pwInput.SetValue("")
	m.pwInput.Focus()
}

func (m model) updatePassword(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.mode = modeNormal
		m.pwInput.SetValue("")
		m.queue = nil
		m.status = "ready"
		return m, nil

	case "enter":
		m.password = m.pwInput.Value()
		m.pwInput.SetValue("")
		m.mode = modeNormal
		return m, m.startNext()
	}

	var cmd tea.Cmd
	m.pwInput, cmd = m.pwInput.Update(msg)
	return m, cmd
}

// enterInsert opens the entry dialog. With edit >= 0 it edits that entry
// in place, otherwise it adds a new one.
func (m *model) enterInsert(edit int) {
	m.mode = modeInsert
	m.editing = edit
	m.focus = 0
	for i := range m.inputs {
		m.inputs[i].SetValue("")
		m.inputs[i].Blur()
	}
	if edit >= 0 {
		m.inputs[0].SetValue(m.cfg.Entries[edit].Source)
		m.inputs[1].SetValue(m.cfg.Entries[edit].Target)
	}
	m.inputs[0].Focus()
	m.inputs[0].CursorEnd()
}

// saveEntry validates the dialog fields, stores the entry (in place when
// editing, appended when adding) and persists the config to rsynctool.json.
func (m *model) saveEntry() {
	src := strings.TrimSpace(m.inputs[0].Value())
	dst := strings.TrimSpace(m.inputs[1].Value())
	if src == "" || dst == "" {
		m.status = errStyle.Render("source and target are required")
		return
	}
	if m.editing >= 0 {
		m.cfg.Entries[m.editing] = Entry{Source: src, Target: dst}
		m.dir = m.editing
	} else {
		m.cfg.Entries = append(m.cfg.Entries, Entry{Source: src, Target: dst})
		m.dir = len(m.cfg.Entries) - 1
	}
	if err := saveConfig(m.cfg); err != nil {
		m.status = errStyle.Render("saving " + configPath + ": " + err.Error())
	} else {
		m.status = okStyle.Render("entry saved to " + configPath)
	}
	m.mode = modeNormal
}

// deleteEntry removes the selected entry and persists the config. The last
// entry cannot be deleted because loadConfig rejects an empty entry list.
func (m *model) deleteEntry() {
	if len(m.cfg.Entries) <= 1 {
		m.status = errStyle.Render("cannot delete the last entry")
		return
	}
	removed := m.cfg.Entries[m.dir]
	m.cfg.Entries = append(m.cfg.Entries[:m.dir], m.cfg.Entries[m.dir+1:]...)
	if m.dir >= len(m.cfg.Entries) {
		m.dir = len(m.cfg.Entries) - 1
	}
	if err := saveConfig(m.cfg); err != nil {
		m.status = errStyle.Render("saving " + configPath + ": " + err.Error())
	} else {
		m.status = okStyle.Render("deleted " + removed.Source)
	}
}

func (m *model) setFocus(i int) {
	m.focus = i
	for j := range m.inputs {
		if j == i {
			m.inputs[j].Focus()
		} else {
			m.inputs[j].Blur()
		}
	}
}

func (m model) updateInsert(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.mode = modeNormal
		m.status = "ready"
		return m, nil

	case "tab", "down":
		m.setFocus((m.focus + 1) % len(m.inputs))
		return m, nil

	case "shift+tab", "up":
		m.setFocus((m.focus + len(m.inputs) - 1) % len(m.inputs))
		return m, nil

	case "enter":
		if m.focus < len(m.inputs)-1 {
			m.setFocus(m.focus + 1)
			return m, nil
		}
		m.saveEntry()
		return m, nil
	}

	var cmd tea.Cmd
	m.inputs[m.focus], cmd = m.inputs[m.focus].Update(msg)
	return m, cmd
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {

	case tea.WindowSizeMsg:
		headerHeight := m.headerHeight()
		vpHeight := msg.Height - headerHeight - 6 // border + overall bar with blank lines + help line
		if vpHeight < 3 {
			vpHeight = 3
		}
		if !m.ready {
			m.viewport = viewport.New(viewport.WithWidth(msg.Width-4), viewport.WithHeight(vpHeight))
			m.ready = true
		} else {
			m.viewport.SetWidth(msg.Width - 4)
			m.viewport.SetHeight(vpHeight)
		}
		m.viewport.SetContent(strings.Join(m.output, "\n"))
		return m, nil

	case lineMsg:
		m.ingestLine(string(msg))
		return m, m.listen()

	case doneMsg:
		m.running = false
		m.proc = nil
		m.curFile = -1
		if msg.err == nil && m.overallTotal > 0 {
			m.overallDone = m.overallTotal
		}
		if msg.err != nil {
			m.status = errStyle.Render("rsync failed: " + msg.err.Error())
			m.queue = nil
			m.password = ""
			return m, nil
		}
		m.status = okStyle.Render("done")
		return m, m.startNext()

	case tea.KeyMsg:
		if msg.String() == "ctrl+c" {
			if m.running && m.proc != nil {
				_ = m.proc.Process.Kill()
			}
			return m, tea.Quit
		}

		if m.mode == modeInsert {
			return m.updateInsert(msg)
		}
		if m.mode == modePassword {
			return m.updatePassword(msg)
		}

		key := msg.String()
		if key != "d" {
			m.pendingD = false
		}

		switch key {

		case "q":
			if m.running && m.proc != nil {
				_ = m.proc.Process.Kill()
			}
			return m, tea.Quit

		case "x":
			if m.running && m.proc != nil {
				m.queue = nil
				m.password = ""
				_ = m.proc.Process.Kill()
				m.status = "cancelled"
			}
			return m, nil

		case "k":
			if m.dir > 0 {
				m.dir--
			}
			return m, nil

		case "j":
			if m.dir < len(m.cfg.Entries)-1 {
				m.dir++
			}
			return m, nil

		case "d":
			if m.pendingD {
				m.pendingD = false
				if !m.running {
					m.deleteEntry()
				}
			} else {
				m.pendingD = true
			}
			return m, nil

		case "i":
			if !m.running {
				m.enterInsert(-1)
			}
			return m, nil

		case "e":
			if !m.running {
				m.enterInsert(m.dir)
			}
			return m, nil

		case "enter":
			if !m.running {
				m.queue = []int{m.dir}
				m.enterPassword()
			}
			return m, nil

		case "a":
			if !m.running {
				m.queue = m.queue[:0]
				for i := range m.cfg.Entries {
					m.queue = append(m.queue, i)
				}
				m.enterPassword()
			}
			return m, nil
		}
	}

	var cmd tea.Cmd
	m.viewport, cmd = m.viewport.Update(msg)
	return m, cmd
}

func (m model) headerHeight() int {
	// title + blank + target line + blank + entries + blank + status
	return 1 + 1 + 1 + 1 + len(m.cfg.Entries) + 1 + 1
}

func (m model) viewInsert() string {
	title := "Add entry"
	if m.editing >= 0 {
		title = "Edit entry"
	}

	var b strings.Builder
	b.WriteString(titleStyle.Render(title) + "\n\n")
	b.WriteString("Source: " + m.inputs[0].View() + "\n")
	b.WriteString("Target: " + m.inputs[1].View())

	var out strings.Builder
	out.WriteString(titleStyle.Render("rsynctool") + dimStyle.Render("  ("+configPath+")"))
	out.WriteString("\n\n")
	out.WriteString(borderStyle.Render(b.String()) + "\n\n")
	out.WriteString(dimStyle.Render("tab/enter: next field  enter (on target): save  esc: cancel"))
	return out.String()
}

func (m model) viewPassword() string {
	title := "Sync all " + strconv.Itoa(len(m.queue)) + " entries"
	if len(m.queue) == 1 {
		e := m.cfg.Entries[m.queue[0]]
		title = "Sync " + e.Source + "  ->  " + e.Target
	}

	var b strings.Builder
	b.WriteString(titleStyle.Render(title) + "\n\n")
	b.WriteString("Password: " + m.pwInput.View())

	var out strings.Builder
	out.WriteString(titleStyle.Render("rsynctool") + dimStyle.Render("  ("+configPath+")"))
	out.WriteString("\n\n")
	out.WriteString(borderStyle.Render(b.String()) + "\n\n")
	out.WriteString(dimStyle.Render("enter: start sync  esc: cancel"))
	return out.String()
}

func (m model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	return v
}

func (m model) render() string {
	if m.mode == modeInsert {
		return m.viewInsert()
	}
	if m.mode == modePassword {
		return m.viewPassword()
	}

	var b strings.Builder

	b.WriteString(titleStyle.Render("rsynctool") + dimStyle.Render("  ("+configPath+")"))
	b.WriteString("\n\n")

	b.WriteString(dimStyle.Render(m.cfg.SourceRoot+"/<source>  ->  "+m.cfg.Target+":"+m.cfg.DestRoot+"/<target>") + "\n\n")

	for i, e := range m.cfg.Entries {
		cursor := "  "
		line := e.Source + "  ->  " + e.Target
		if i == m.dir {
			cursor = "> "
			line = selectedStyle.Render(line)
		}
		b.WriteString(cursor + line + "\n")
	}
	b.WriteString("\n")

	b.WriteString(m.status + "\n")

	if m.ready {
		b.WriteString(borderStyle.Render(m.viewport.View()) + "\n")
	}

	overallPct := 0
	if m.overallTotal > 0 {
		overallPct = m.overallDone * 100 / m.overallTotal
	}
	overall := fmt.Sprintf("overall  %s %3d%%", progressBar(overallPct, 30), overallPct)
	if m.overallTotal > 0 {
		overall += dimStyle.Render(fmt.Sprintf("  %d/%d files", m.overallDone, m.overallTotal))
	}
	b.WriteString("\n" + overall + "\n\n")

	help := "j/k: move  i: add entry  e: edit  dd: delete  enter: sync  a: sync all  x: cancel  q: quit"
	b.WriteString(dimStyle.Render(help))

	return b.String()
}
