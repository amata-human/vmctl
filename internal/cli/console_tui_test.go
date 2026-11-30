// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

var _ consoleTerminalFile = consoleTerminalOutput{}

func TestConsoleUILayoutCentersBoundedResizablePanel(t *testing.T) {
	tests := []struct {
		name                          string
		width, height                 int
		panelWidth, panelHeight       int
		terminalWidth, terminalHeight int
		panelX, panelY                int
		terminalX, terminalY          int
	}{
		{
			name: "standard", width: 80, height: 24,
			panelWidth: 76, panelHeight: 22, terminalWidth: 74, terminalHeight: 19,
			panelX: 2, panelY: 1, terminalX: 3, terminalY: 3,
		},
		{
			name: "bounded large", width: 160, height: 50,
			panelWidth: 120, panelHeight: 40, terminalWidth: 118, terminalHeight: 37,
			panelX: 20, panelY: 5, terminalX: 21, terminalY: 7,
		},
		{
			name: "small", width: 42, height: 10,
			panelWidth: 38, panelHeight: 8, terminalWidth: 36, terminalHeight: 5,
			panelX: 2, panelY: 1, terminalX: 3, terminalY: 3,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := newConsoleUILayout(test.width, test.height)
			if got.panelWidth != test.panelWidth || got.panelHeight != test.panelHeight ||
				got.terminalWidth != test.terminalWidth || got.terminalHeight != test.terminalHeight ||
				got.panelX != test.panelX || got.panelY != test.panelY ||
				got.terminalX != test.terminalX || got.terminalY != test.terminalY {
				t.Fatalf("layout = %+v", got)
			}
		})
	}
}

func TestConsoleUIResizeChangesOnlyFlexibleTerminalRegion(t *testing.T) {
	model := newConsoleUIModel("node")
	t.Cleanup(func() {
		if err := model.terminal.Close(); err != nil {
			t.Errorf("close terminal: %v", err)
		}
	})

	updated, cmd := model.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	if cmd != nil || updated != model {
		t.Fatalf("resize update = (%T, %v), want same model and no command", updated, cmd)
	}
	if model.terminal.Width() != 94 || model.terminal.Height() != 25 {
		t.Fatalf("terminal size = %dx%d, want 94x25", model.terminal.Width(), model.terminal.Height())
	}
	if consoleHeaderHeight != 1 {
		t.Fatalf("console header height = %d, want fixed height 1", consoleHeaderHeight)
	}
}

func TestConsoleUISizePollingReportsResizeWithoutSignal(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	sizes := []tea.WindowSizeMsg{{Width: 110, Height: 34}, {Width: 82, Height: 24}}
	next := 0
	received := make(chan tea.WindowSizeMsg, len(sizes))
	result := make(chan error, 1)
	go func() {
		result <- pollConsoleUISize(ctx, time.Millisecond, func() (int, int, error) {
			size := sizes[min(next, len(sizes)-1)]
			next++
			return size.Width, size.Height, nil
		}, func(size tea.WindowSizeMsg) {
			received <- size
			if size == sizes[1] {
				cancel()
			}
		})
	}()
	for _, want := range sizes {
		select {
		case got := <-received:
			if got != want {
				t.Fatalf("resize = %+v, want %+v", got, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("resize polling did not report %+v", want)
		}
	}
	if err := <-result; err != context.Canceled {
		t.Fatalf("resize polling error = %v, want context cancellation", err)
	}
}

func TestConsoleUIViewKeepsGuestEscapeSequencesInsideFramedTerminal(t *testing.T) {
	model := newConsoleUIModel("node")
	t.Cleanup(func() {
		if err := model.terminal.Close(); err != nil {
			t.Errorf("close terminal: %v", err)
		}
	})
	if _, cmd := model.Update(consoleUIOutputMsg("discarded\x1b[2Jguest login:")); cmd != nil {
		t.Fatalf("guest output command = %v, want nil", cmd)
	}

	view := model.View()
	if !view.AltScreen {
		t.Fatal("console view does not use the alternate screen")
	}
	for _, want := range []string{"machine: node", "serial console", "exit: ~.", "help: ~?", "guest login:"} {
		if !strings.Contains(view.Content, want) {
			t.Fatalf("console view does not contain %q: %q", want, view.Content)
		}
	}
	if got := lipgloss.Width(view.Content); got != model.layout.windowWidth {
		t.Fatalf("console view width = %d, want %d", got, model.layout.windowWidth)
	}
	if got := lipgloss.Height(view.Content); got != model.layout.windowHeight {
		t.Fatalf("console view height = %d, want %d", got, model.layout.windowHeight)
	}
	if view.Cursor == nil {
		t.Fatal("console view does not expose the guest cursor")
	}
}

func TestConsoleUIUsesSSHStyleEscapes(t *testing.T) {
	model := newConsoleUIModel("node")
	t.Cleanup(func() {
		if err := model.terminal.Close(); err != nil {
			t.Errorf("close terminal: %v", err)
		}
	})

	if _, cmd := model.handleKey(consoleKey("~")); cmd != nil || !model.escapePending {
		t.Fatalf("initial escape = (pending %t, command %v)", model.escapePending, cmd)
	}
	if _, cmd := model.handleKey(consoleKey("?")); cmd != nil || !model.helpActive || !model.atLineStart {
		t.Fatalf("escape help = (active %t, line start %t, command %v)", model.helpActive, model.atLineStart, cmd)
	}
	if !strings.Contains(model.View().Content, "escape help") {
		t.Fatal("escape help did not replace the fixed header metadata")
	}

	if _, cmd := model.handleKey(consoleKey("~")); cmd != nil || !model.escapePending {
		t.Fatalf("detach escape prefix = (pending %t, command %v)", model.escapePending, cmd)
	}
	_, cmd := model.handleKey(consoleKey("."))
	if cmd == nil {
		t.Fatal("detach escape returned no command")
	}
	result := cmd()
	if _, ok := result.(tea.QuitMsg); !ok {
		t.Fatalf("detach command returned %T, want tea.QuitMsg", result)
	}
}

func TestConsoleHeaderRetainsMachineAndExitMetadata(t *testing.T) {
	header := consoleHeaderText("a-machine-name-that-is-long-enough-to-require-truncation", 74, false)
	for _, want := range []string{"machine:", "exit: ~.", "help: ~?", "send ~: ~~"} {
		if !strings.Contains(header, want) {
			t.Fatalf("console header %q does not contain %q", header, want)
		}
	}
	if got := lipgloss.Width(header); got > 74 {
		t.Fatalf("console header width = %d, want no more than 74", got)
	}
	compact := consoleHeaderText("a-machine-name-that-is-long-enough-to-require-truncation", 36, false)
	for _, want := range []string{"machine:", "~. exit"} {
		if !strings.Contains(compact, want) {
			t.Fatalf("compact console header %q does not contain %q", compact, want)
		}
	}
}

func TestConsoleUIDoubleEscapeSendsLiteralTilde(t *testing.T) {
	model := newConsoleUIModel("node")
	t.Cleanup(func() {
		if err := model.terminal.Close(); err != nil {
			t.Errorf("close terminal: %v", err)
		}
	})
	read := make(chan struct {
		data string
		err  error
	}, 1)
	go func() {
		buffer := make([]byte, 1)
		_, err := io.ReadFull(model.terminal, buffer)
		read <- struct {
			data string
			err  error
		}{data: string(buffer), err: err}
	}()

	if _, cmd := model.handleKey(consoleKey("~")); cmd != nil {
		t.Fatalf("initial escape command = %v, want nil", cmd)
	}
	_, cmd := model.handleKey(consoleKey("~"))
	if cmd == nil {
		t.Fatal("literal escape returned no command")
	}
	if msg := cmd(); msg != nil {
		t.Fatalf("literal escape command returned %T, want nil", msg)
	}
	result := <-read
	if result.err != nil || result.data != "~" {
		t.Fatalf("literal escape = %q, %v, want %q", result.data, result.err, "~")
	}
}

func consoleKey(text string) tea.KeyPressMsg {
	runes := []rune(text)
	key := tea.Key{Text: text}
	if len(runes) == 1 {
		key.Code = runes[0]
	}
	return tea.KeyPressMsg(key)
}
