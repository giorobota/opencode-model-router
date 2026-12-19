package main

import (
	"io"
	"os"
)

func consoleStyle(out io.Writer, sgr, text string) string {
	if os.Getenv("NO_COLOR") != "" || !isTerminal(out) {
		return text
	}
	return "\x1b[" + sgr + "m" + text + "\x1b[0m"
}
