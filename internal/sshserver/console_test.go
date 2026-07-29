package sshserver

import "testing"

func TestParseConsoleCommand(t *testing.T) {
	tests := []struct {
		line string
		kind consoleCommandKind
		path string
		name string
		oneK bool
	}{
		{"", consoleCommandResume, "", "", false},
		{".", consoleCommandClose, "", "", false},
		{"xmodem-send /tmp/u-boot.bin 1k", consoleCommandXModemSend, "/tmp/u-boot.bin", "", true},
		{"ymodem-send /tmp/firmware.bin remote.bin", consoleCommandYModemSend, "/tmp/firmware.bin", "remote.bin", false},
	}
	for _, test := range tests {
		command, err := parseConsoleCommand(test.line)
		if err != nil {
			t.Fatalf("parseConsoleCommand(%q): %v", test.line, err)
		}
		if command.kind != test.kind || command.path != test.path || command.remoteName != test.name || command.oneK != test.oneK {
			t.Fatalf("parseConsoleCommand(%q) = %+v", test.line, command)
		}
	}
}

func TestParseConsoleCommandRejectsInvalidMode(t *testing.T) {
	if _, err := parseConsoleCommand("xmodem-send file.bin 2k"); err == nil {
		t.Fatal("invalid XMODEM mode was accepted")
	}
}

func TestParseConsoleCommandAcceptsQuotedFile(t *testing.T) {
	command, err := parseConsoleCommand(`xmodem-send "/tmp/u boot.bin" 1k`)
	if err != nil {
		t.Fatal(err)
	}
	if command.path != "/tmp/u boot.bin" || !command.oneK {
		t.Fatalf("command = %+v", command)
	}
}

func TestResolveCtrlAEscape(t *testing.T) {
	forward, xmodem := resolveCtrlAEscape(0x13)
	if !xmodem || len(forward) != 0 {
		t.Fatalf("Ctrl-A Ctrl-S = forward=%v xmodem=%v", forward, xmodem)
	}

	forward, xmodem = resolveCtrlAEscape(0x01)
	if xmodem || len(forward) != 1 || forward[0] != 0x01 {
		t.Fatalf("Ctrl-A Ctrl-A = forward=%v xmodem=%v", forward, xmodem)
	}

	forward, xmodem = resolveCtrlAEscape('z')
	if xmodem || len(forward) != 2 || forward[0] != 0x01 || forward[1] != 'z' {
		t.Fatalf("Ctrl-A z = forward=%v xmodem=%v", forward, xmodem)
	}
}
