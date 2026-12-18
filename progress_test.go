package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestProgressKeepsPartialOutputIntact(t *testing.T) {
	var terminal bytes.Buffer
	line := &progressLine{display: &terminal}
	writer := progressWriter{line: line, out: &terminal}

	line.set("1 in progress")
	writer.Write([]byte("OpenCode "))
	line.set("2 in progress")
	writer.Write([]byte("output\n"))
	line.close()

	want := "\r\x1b[2K\x1b[?7l1 in progress\x1b[?7h\r\x1b[2K" +
		"OpenCode output\n" + "\r\x1b[2K\x1b[?7l2 in progress\x1b[?7h\r\x1b[2K"
	if actual := terminal.String(); actual != want {
		t.Fatalf("terminal output\n got: %q\nwant: %q", actual, want)
	}
}

func TestProgressFinishesPartialLineBeforeFinalStatus(t *testing.T) {
	var diagnostic bytes.Buffer
	line := &progressLine{display: &diagnostic}
	writer := progressWriter{line: line, out: &diagnostic}

	line.set("1 in progress")
	writer.Write([]byte("last output"))
	line.close()
	diagnostic.WriteString("done\n")
	if !strings.HasSuffix(diagnostic.String(), "last output\ndone\n") {
		t.Fatalf("progress broke final output: %q", diagnostic.String())
	}
}
