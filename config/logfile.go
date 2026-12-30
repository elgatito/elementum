package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"sync"

	"gopkg.in/natefinch/lumberjack.v2"
)

const (
	maxLogSize  = 10 // MB, then a new file starts
	maxEarlyLog = 1 << 20
	maxCrashLog = 1 << 20
)

// LogFile is Elementum's own log, next to what Kodi's log, the system journal or `docker logs` get from stdout.
// It keeps the first lines until the settings name the folder.
var LogFile = &logFile{}

type logFile struct {
	mu    sync.Mutex
	early []byte
	w     *lumberjack.Logger
}

func (l *logFile) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.w != nil {
		return l.w.Write(p)
	}
	if len(l.early) < maxEarlyLog {
		l.early = append(l.early, p...)
	}
	return len(p), nil
}

// Path is the file in use, "" before Open.
func (l *logFile) Path() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.w == nil {
		return ""
	}
	return l.w.Filename
}

// CrashPath is where Go writes a crash, until the next start moves it into the log.
func (l *logFile) CrashPath() string { return l.Path() + ".crash" }

// Open writes to path from now on, keeping that many full files. When it fails, the file in use stays.
func (l *logFile) Open(path string, backups int) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	w := l.w
	if w != nil {
		w.Close() // the next write opens it again: its folder may have been deleted
	}
	if w == nil || w.Filename != path {
		w = &lumberjack.Logger{Filename: path, MaxSize: maxLogSize, MaxBackups: backups}
	}
	if _, err := w.Write(l.early); err != nil {
		return err
	}
	l.w, l.early = w, nil
	return catchCrash(w, path+".crash")
}

// Close lets go of the file; a later line opens it again.
func (l *logFile) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.w != nil {
		l.w.Close()
	}
}

// catchCrash has Go write a crash to path too, as otherwise only stderr gets it, and moves the previous one into the log.
func catchCrash(w *lumberjack.Logger, path string) error {
	if crash, err := os.ReadFile(path); err == nil && len(crash) > 0 {
		fmt.Fprintf(w, "Elementum crashed the last time:\n%s\n", crash[:min(len(crash), maxCrashLog)])
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer f.Close() // Go keeps its own handle
	return debug.SetCrashOutput(f, debug.CrashOptions{})
}
