package main

import (
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

type progressLine struct {
	mu      sync.Mutex
	display io.Writer
	text    string
	visible bool
	partial bool
}

func isTerminal(writer io.Writer) bool {
	file, ok := writer.(*os.File)
	if !ok || os.Getenv("TERM") == "dumb" {
		return false
	}
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func (line *progressLine) draw() {
	if line.text == "" || line.partial {
		return
	}
	// Suppress wrapping while drawing the line so it can be cleared on narrow terminals.
	fmt.Fprintf(line.display, "\r\x1b[2K\x1b[?7l%s\x1b[?7h", line.text)
	line.visible = true
}

func (line *progressLine) clear() {
	if line.visible {
		fmt.Fprint(line.display, "\r\x1b[2K")
		line.visible = false
	}
}

func (line *progressLine) set(text string) {
	line.mu.Lock()
	defer line.mu.Unlock()
	if line.text == text {
		return
	}
	line.clear()
	line.text = text
	line.draw()
}

func (line *progressLine) close() {
	line.mu.Lock()
	defer line.mu.Unlock()
	line.clear()
	if line.partial {
		fmt.Fprintln(line.display)
	}
	line.text = ""
}

type progressWriter struct {
	line *progressLine
	out  io.Writer
}

func (writer progressWriter) Write(data []byte) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	line := writer.line
	line.mu.Lock()
	defer line.mu.Unlock()
	line.clear()
	count, err := writer.out.Write(data)
	if count > 0 {
		line.partial = data[count-1] != '\n'
	}
	line.draw()
	return count, err
}

func watchTaskProgress(line *progressLine, path string, step trackedStep, initial trackerStatus) func() {
	update := func(status trackerStatus) {
		elapsed := time.Since(*step.StartedAt).Truncate(time.Second)
		line.set(fmt.Sprintf("%s | %s · %s", status.summary(), step.ID, elapsed))
	}
	update(initial)
	stop := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		ticker := time.NewTicker(400 * time.Millisecond)
		defer ticker.Stop()
		status := initial
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if state, err := readTracker(path); err == nil {
					status = state.status()
				}
				update(status)
			}
		}
	}()
	return func() {
		close(stop)
		<-finished
		line.close()
	}
}
