package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func readLog(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestLogFile(t *testing.T) {
	dir := t.TempDir()
	first, second := filepath.Join(dir, "a", "elementum.log"), filepath.Join(dir, "b", "elementum.log")
	l := &logFile{}
	defer l.Close()
	open := func(path string) {
		t.Helper()
		if err := l.Open(path, 1); err != nil {
			t.Fatal(err)
		}
	}
	l.Write([]byte("early\n"))
	open(first)
	l.Write([]byte("one\n"))
	open(first) // the settings are read again
	l.Write([]byte("two\n"))
	if got := readLog(t, first); got != "early\none\ntwo\n" {
		t.Errorf("got %q", got)
	}

	os.RemoveAll(filepath.Dir(first)) // as the temporary folder on a reload
	open(first)
	l.Write([]byte("three\n"))
	if got := readLog(t, first); got != "three\n" {
		t.Errorf("after the folder was deleted: %q", got)
	}

	open(second)
	l.Write([]byte("four\n"))
	os.WriteFile(filepath.Join(dir, "file"), nil, 0o600)
	if l.Open(filepath.Join(dir, "file", "elementum.log"), 1) == nil {
		t.Error("a folder that cannot be made is an error")
	}
	l.Write([]byte("five\n"))
	if got := readLog(t, second); got != "four\nfive\n" || l.Path() != second {
		t.Errorf("a failure keeps the file: %q in %s", got, l.Path())
	}
}

func TestCrashIsInTheLog(t *testing.T) {
	const env = "ELEMENTUM_TEST_CRASH"
	if path := os.Getenv(env); path != "" {
		if err := LogFile.Open(path, 1); err != nil {
			t.Fatal(err)
		}
		go panic("the crash")
		select {}
	}
	path := filepath.Join(t.TempDir(), "elementum.log")
	cmd := exec.Command(os.Args[0], "-test.run", t.Name())
	cmd.Env = append(os.Environ(), env+"="+path)
	if cmd.Run() == nil {
		t.Fatal("it did not crash")
	}
	l := &logFile{}
	defer l.Close()
	for range 2 {
		if err := l.Open(path, 1); err != nil {
			t.Fatal(err)
		}
	}
	if got := readLog(t, path); strings.Count(got, "panic: the crash") != 1 || !strings.Contains(got, "goroutine ") {
		t.Errorf("got %q", got)
	}
}

func TestOpenLogFile(t *testing.T) {
	args, file := Args, LogFile
	defer func() { Args, LogFile = args, file }()
	Args.LogPath = ""
	profile, chosen := t.TempDir(), t.TempDir()
	fallback := filepath.Join(profile, "logs", "elementum.log")
	os.WriteFile(filepath.Join(chosen, "file"), nil, 0o600)
	for name, c := range map[string]struct {
		setting any
		want    string
	}{
		"an older add-on":         {nil, fallback},
		"not set":                 {"", fallback},
		"reset":                   {"/", fallback},
		"Kodi's path, without it": {"special://temp/elementum_logs/", fallback},
		"a network folder":        {"smb://nas/logs/", fallback},
		"a folder it cannot make": {filepath.Join(chosen, "file", "logs"), fallback},
		"a new folder":            {filepath.Join(chosen, "new"), filepath.Join(chosen, "new", "elementum.log")},
	} {
		LogFile = &logFile{}
		s := XbmcSettings{}
		if c.setting != nil {
			s["logs_path"] = c.setting
		}
		openLogFile(nil, s, profile)
		if got := LogFile.Path(); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
		LogFile.Close()
	}

	LogFile = &logFile{}
	Args.LogPath = "set"
	if openLogFile(nil, XbmcSettings{}, profile); LogFile.Path() != "" {
		t.Error("-logPath has its own file")
	}
}
