// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/vt"
	"golang.org/x/sys/unix"
)

const (
	consolePanelMaxWidth  = 120
	consolePanelMaxHeight = 40
	consolePanelMarginX   = 2
	consolePanelMarginY   = 1
	consoleHeaderHeight   = 1
	consoleBorderWidth    = 2
	consoleBorderHeight   = 2
	consoleResizeInterval = 100 * time.Millisecond
)

type consoleTerminalOutput struct {
	io.Writer
	terminal consoleTerminalFile
}

type consoleTerminalFile interface {
	io.ReadWriteCloser
	Fd() uintptr
}

func (w consoleTerminalOutput) Read(data []byte) (int, error) { return w.terminal.Read(data) }

func (w consoleTerminalOutput) Close() error { return nil }

func (w consoleTerminalOutput) Fd() uintptr { return w.terminal.Fd() }

func consoleTUIOutput(input io.Reader, output io.Writer) (io.Writer, bool) {
	inputFile, inputOK := input.(interface{ Fd() uintptr })
	if !inputOK || !consoleFileDescriptorIsTerminal(inputFile.Fd()) {
		return nil, false
	}
	underlying := output
	if tracked, ok := output.(*trackedWriter); ok {
		underlying = tracked.writer
	}
	outputFile, outputOK := underlying.(consoleTerminalFile)
	if !outputOK || !consoleFileDescriptorIsTerminal(outputFile.Fd()) {
		return nil, false
	}
	return consoleTerminalOutput{Writer: output, terminal: outputFile}, true
}

func consoleFileDescriptorIsTerminal(fd uintptr) bool {
	_, err := unix.IoctlGetTermios(int(fd), unix.TCGETS)
	return err == nil
}

type consoleUILayout struct {
	windowWidth, windowHeight     int
	panelWidth, panelHeight       int
	terminalWidth, terminalHeight int
	panelX, panelY                int
	terminalX, terminalY          int
}

func newConsoleUILayout(width, height int) consoleUILayout {
	width = max(width, 1)
	height = max(height, 1)
	panelWidth := min(consolePanelMaxWidth, max(width-consolePanelMarginX*2, 1))
	panelHeight := min(consolePanelMaxHeight, max(height-consolePanelMarginY*2, 1))
	if width < consoleBorderWidth+1 {
		panelWidth = width
	}
	if height < consoleBorderHeight+consoleHeaderHeight+1 {
		panelHeight = height
	}
	terminalWidth := max(panelWidth-consoleBorderWidth, 1)
	terminalHeight := max(panelHeight-consoleBorderHeight-consoleHeaderHeight, 1)
	panelX := max((width-panelWidth)/2, 0)
	panelY := max((height-panelHeight)/2, 0)
	return consoleUILayout{
		windowWidth: width, windowHeight: height,
		panelWidth: panelWidth, panelHeight: panelHeight,
		terminalWidth: terminalWidth, terminalHeight: terminalHeight,
		panelX: panelX, panelY: panelY,
		terminalX: panelX + 1, terminalY: panelY + 1 + consoleHeaderHeight,
	}
}

type consoleUIOutputMsg []byte

type consoleUITransferDoneMsg struct {
	err error
}

type consoleUIResizeFailedMsg struct{}

type consoleUIModel struct {
	machine       string
	terminal      *vt.SafeEmulator
	layout        consoleUILayout
	atLineStart   bool
	escapePending bool
	helpActive    bool
	cursorVisible bool
	cursorStyle   vt.CursorStyle
	cursorSteady  bool
	sessionErr    error
}

func newConsoleUIModel(machine string) *consoleUIModel {
	layout := newConsoleUILayout(80, 24)
	model := &consoleUIModel{
		machine: machine, terminal: vt.NewSafeEmulator(layout.terminalWidth, layout.terminalHeight),
		layout: layout, atLineStart: true, cursorVisible: true,
	}
	model.terminal.SetCallbacks(vt.Callbacks{
		CursorVisibility: func(visible bool) { model.cursorVisible = visible },
		CursorStyle: func(style vt.CursorStyle, steady bool) {
			model.cursorStyle = style
			model.cursorSteady = steady
		},
	})
	return model
}

func (m *consoleUIModel) Init() tea.Cmd { return nil }

func (m *consoleUIModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.layout = newConsoleUILayout(msg.Width, msg.Height)
		m.terminal.Resize(m.layout.terminalWidth, m.layout.terminalHeight)
	case consoleUIOutputMsg:
		if _, err := m.terminal.Write(msg); err != nil {
			m.sessionErr = err
			return m, tea.Quit
		}
	case consoleUITransferDoneMsg:
		m.sessionErr = consoleTransferError(msg.err, false)
		return m, tea.Quit
	case consoleUIResizeFailedMsg:
		return m, tea.Quit
	case tea.KeyPressMsg:
		return m.handleKey(msg)
	case tea.PasteMsg:
		m.helpActive = false
		m.atLineStart = pastedTextEndsLine(msg.Content)
		return m, func() tea.Msg {
			m.terminal.Paste(msg.Content)
			return nil
		}
	}
	return m, nil
}

func (m *consoleUIModel) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.Key()
	text := key.Text
	if m.escapePending {
		m.escapePending = false
		switch text {
		case ".":
			return m, tea.Quit
		case "~":
			m.helpActive = false
			m.atLineStart = false
			return m, m.sendText("~")
		case "?":
			m.helpActive = true
			m.atLineStart = true
			return m, nil
		default:
			m.helpActive = false
			m.atLineStart = consoleKeyEndsLine(key)
			return m, m.sendEscapedKey(msg)
		}
	}
	if m.atLineStart && text == "~" {
		m.escapePending = true
		return m, nil
	}
	m.helpActive = false
	m.atLineStart = consoleKeyEndsLine(key)
	return m, m.sendKey(msg)
}

func (m *consoleUIModel) sendText(text string) tea.Cmd {
	return func() tea.Msg {
		m.terminal.SendText(text)
		return nil
	}
}

func (m *consoleUIModel) sendKey(msg tea.KeyPressMsg) tea.Cmd {
	return func() tea.Msg {
		m.terminal.SendKey(vt.KeyPressEvent(msg.Key()))
		return nil
	}
}

func (m *consoleUIModel) sendEscapedKey(msg tea.KeyPressMsg) tea.Cmd {
	return func() tea.Msg {
		m.terminal.SendText("~")
		m.terminal.SendKey(vt.KeyPressEvent(msg.Key()))
		return nil
	}
}

func consoleKeyEndsLine(key tea.Key) bool {
	if key.Code == tea.KeyEnter || key.Code == tea.KeyReturn || key.Code == tea.KeyKpEnter {
		return true
	}
	return pastedTextEndsLine(key.Text)
}

func pastedTextEndsLine(text string) bool {
	return strings.HasSuffix(text, "\r") || strings.HasSuffix(text, "\n")
}

func (m *consoleUIModel) View() tea.View {
	if m.layout.panelWidth < consoleBorderWidth+1 || m.layout.panelHeight < consoleBorderHeight+consoleHeaderHeight+1 {
		view := tea.NewView(lipgloss.Place(m.layout.windowWidth, m.layout.windowHeight, lipgloss.Center, lipgloss.Center, "terminal too small"))
		view.AltScreen = true
		return view
	}

	headerText := consoleHeaderText(m.machine, m.layout.terminalWidth, m.helpActive)
	header := lipgloss.NewStyle().
		Width(m.layout.terminalWidth).
		MaxWidth(m.layout.terminalWidth).
		Height(consoleHeaderHeight).
		MaxHeight(consoleHeaderHeight).
		Bold(true).
		Foreground(lipgloss.Color("230")).
		Background(lipgloss.Color("62")).
		Render(headerText)
	terminal := lipgloss.NewStyle().
		Width(m.layout.terminalWidth).
		MaxWidth(m.layout.terminalWidth).
		Height(m.layout.terminalHeight).
		MaxHeight(m.layout.terminalHeight).
		Render(m.terminal.Render())
	panel := lipgloss.NewStyle().
		Width(m.layout.panelWidth).
		Height(m.layout.panelHeight).
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("241")).
		Render(lipgloss.JoinVertical(lipgloss.Left, header, terminal))
	view := tea.NewView(lipgloss.Place(
		m.layout.windowWidth, m.layout.windowHeight,
		lipgloss.Center, lipgloss.Center, panel,
	))
	view.AltScreen = true
	if m.cursorVisible {
		position := m.terminal.CursorPosition()
		cursor := tea.NewCursor(m.layout.terminalX+position.X, m.layout.terminalY+position.Y)
		cursor.Color = m.terminal.CursorColor()
		cursor.Shape = consoleCursorShape(m.cursorStyle)
		cursor.Blink = !m.cursorSteady
		view.Cursor = cursor
	}
	return view
}

func consoleHeaderText(machine string, width int, help bool) string {
	commands := " exit: ~.  •  help: ~?  •  send ~: ~~ "
	if help {
		commands = " escape help  •  ~. exit  •  ~~ send ~  •  ~? help "
	}
	if ansi.StringWidth(commands)+12 > width {
		compactCommands := "  ~. exit "
		if help {
			compactCommands = "  ~. exit  •  ~? help "
		}
		availableMachineWidth := max(width-ansi.StringWidth(compactCommands), 0)
		machineLabel := ansi.Truncate(" machine: "+machine, availableMachineWidth, "…")
		gap := max(width-ansi.StringWidth(machineLabel)-ansi.StringWidth(compactCommands), 0)
		return machineLabel + strings.Repeat(" ", gap) + ansi.Truncate(compactCommands, width, "")
	}
	availableMachineWidth := width - ansi.StringWidth(commands)
	machineLabel := ansi.Truncate(" machine: "+machine+"  •  serial console", availableMachineWidth, "…")
	gap := max(width-ansi.StringWidth(machineLabel)-ansi.StringWidth(commands), 0)
	return machineLabel + strings.Repeat(" ", gap) + commands
}

func consoleCursorShape(style vt.CursorStyle) tea.CursorShape {
	switch style {
	case vt.CursorUnderline:
		return tea.CursorUnderline
	case vt.CursorBar:
		return tea.CursorBar
	default:
		return tea.CursorBlock
	}
}

type consoleUITransferResult struct {
	err error
}

func runConsoleTUI(ctx context.Context, machine string, connection io.ReadWriteCloser, input io.Reader, output io.Writer) error {
	model := newConsoleUIModel(machine)
	program := tea.NewProgram(model, tea.WithContext(ctx), tea.WithInput(input), tea.WithOutput(output), tea.WithFPS(30))
	outputFile, ok := output.(interface{ Fd() uintptr })
	if !ok {
		return errors.Join(errors.New("console TUI output has no terminal file descriptor"), model.terminal.Close(), connection.Close())
	}
	results := make(chan consoleUITransferResult, 2)
	var transfers sync.WaitGroup
	transfers.Add(2)
	go func() {
		defer transfers.Done()
		err := readConsoleUIOutput(connection, program)
		results <- consoleUITransferResult{err: err}
		program.Send(consoleUITransferDoneMsg{err: err})
	}()
	go func() {
		defer transfers.Done()
		_, err := io.Copy(connection, model.terminal)
		results <- consoleUITransferResult{err: err}
		program.Send(consoleUITransferDoneMsg{err: err})
	}()
	resizeCtx, cancelResize := context.WithCancel(ctx)
	resizeResult := make(chan error, 1)
	go func() {
		err := pollConsoleUISize(resizeCtx, consoleResizeInterval, func() (int, int, error) {
			return consoleTerminalSize(outputFile.Fd())
		}, func(size tea.WindowSizeMsg) {
			program.Send(size)
		})
		resizeResult <- err
		if err != nil && resizeCtx.Err() == nil {
			program.Send(consoleUIResizeFailedMsg{})
		}
	}()

	_, programErr := program.Run()
	cancelResize()
	resizeErr := <-resizeResult
	terminalCloseErr := model.terminal.Close()
	connectionCloseErr := connection.Close()
	transfers.Wait()
	close(results)

	var transferErr error
	for result := range results {
		transferErr = errors.Join(transferErr, consoleTransferError(result.err, true))
	}
	if errors.Is(connectionCloseErr, net.ErrClosed) {
		connectionCloseErr = nil
	}
	if errors.Is(programErr, tea.ErrProgramKilled) && ctx.Err() != nil {
		programErr = ctx.Err()
	}
	if errors.Is(resizeErr, context.Canceled) {
		resizeErr = nil
	} else if resizeErr != nil {
		resizeErr = fmt.Errorf("read console terminal size: %w", resizeErr)
	}
	return errors.Join(model.sessionErr, programErr, resizeErr, terminalCloseErr, connectionCloseErr, transferErr)
}

func consoleTerminalSize(fd uintptr) (int, int, error) {
	size, err := unix.IoctlGetWinsize(int(fd), unix.TIOCGWINSZ)
	if err != nil {
		return 0, 0, err
	}
	return int(size.Col), int(size.Row), nil
}

func pollConsoleUISize(ctx context.Context, interval time.Duration, readSize func() (int, int, error), send func(tea.WindowSizeMsg)) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	lastWidth, lastHeight := -1, -1
	for {
		width, height, err := readSize()
		if err != nil {
			return err
		}
		if width > 0 && height > 0 && (width != lastWidth || height != lastHeight) {
			lastWidth, lastHeight = width, height
			send(tea.WindowSizeMsg{Width: width, Height: height})
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func readConsoleUIOutput(connection io.Reader, program *tea.Program) error {
	buffer := make([]byte, 32*1024)
	for {
		count, err := connection.Read(buffer)
		if count > 0 {
			data := append(consoleUIOutputMsg(nil), buffer[:count]...)
			program.Send(data)
		}
		if err != nil {
			return err
		}
	}
}
