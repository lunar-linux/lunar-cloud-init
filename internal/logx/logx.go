// Package logx is the agent's logger: /var/log/cloud-init.log plus stderr
// (which systemd sends to the journal and console), with secret redaction.
package logx

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/lunar-linux/lunar-cloud-init/internal/sysroot"
)

const (
	LogFile    = "/var/log/cloud-init.log"
	OutputFile = "/var/log/cloud-init-output.log"
)

// Logger writes timestamped lines to its log writers and redacts registered
// secrets. Warnings, errors and Consolef lines also go to the console writer
// (stderr, which systemd sends to the journal and the console).
type Logger struct {
	mu      sync.Mutex
	writers []io.Writer
	console io.Writer
	secrets []string
	closers []io.Closer
	// Warnings collects every Warnf message (for status and the console summary).
	Warnings []string
	// Errors collects every Errorf message.
	Errors []string
	now    func() time.Time
	output io.Writer
}

// New returns a Logger writing all lines to w (nil entries are ignored) and
// nothing to a console. Useful in tests.
func New(w ...io.Writer) *Logger {
	l := &Logger{now: time.Now, output: io.Discard, console: io.Discard}
	for _, x := range w {
		if x != nil {
			l.writers = append(l.writers, x)
		}
	}
	return l
}

// Open returns a Logger writing to the log file inside root, with console
// lines going to console. Failing to open the log file is not fatal.
func Open(root *sysroot.Root, console io.Writer) *Logger {
	l := New()
	if console != nil {
		l.console = console
	}
	if f, err := openAppend(root, LogFile); err == nil {
		l.writers = append(l.writers, f)
		l.closers = append(l.closers, f)
	}
	if f, err := openAppend(root, OutputFile); err == nil {
		l.output = f
		l.closers = append(l.closers, f)
	}
	return l
}

func openAppend(root *sysroot.Root, p string) (*os.File, error) {
	if err := root.MkdirAll("/var/log", 0o755); err != nil {
		return nil, err
	}
	return os.OpenFile(root.Path(p), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o640)
}

// Close closes log files.
func (l *Logger) Close() {
	for _, c := range l.closers {
		c.Close()
	}
}

// AddSecret registers a value that must never appear in logs.
func (l *Logger) AddSecret(s string) {
	s = strings.TrimSpace(s)
	if len(s) < 3 {
		return // too short to redact without mangling normal text
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.secrets = append(l.secrets, s)
}

// Redact replaces every registered secret in s.
func (l *Logger) Redact(s string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.redactLocked(s)
}

func (l *Logger) redactLocked(s string) string {
	for _, sec := range l.secrets {
		s = strings.ReplaceAll(s, sec, "REDACTED")
	}
	return s
}

func (l *Logger) log(level string, toConsole bool, format string, args ...any) string {
	msg := l.Redact(fmt.Sprintf(format, args...))
	line := fmt.Sprintf("%s - %s: %s\n", l.now().UTC().Format("2006-01-02 15:04:05"), level, msg)
	l.mu.Lock()
	for _, w := range l.writers {
		io.WriteString(w, line)
	}
	if toConsole {
		prefix := "cloud-init: "
		if level != "INFO" {
			prefix += level + ": "
		}
		io.WriteString(l.console, prefix+msg+"\n")
	}
	l.mu.Unlock()
	return msg
}

// Infof logs at INFO (log file only).
func (l *Logger) Infof(format string, args ...any) { l.log("INFO", false, format, args...) }

// Consolef logs at INFO and also prints the line on the console.
func (l *Logger) Consolef(format string, args ...any) { l.log("INFO", true, format, args...) }

// Warnf logs at WARNING (also on the console) and records the message.
func (l *Logger) Warnf(format string, args ...any) {
	msg := l.log("WARNING", true, format, args...)
	l.mu.Lock()
	l.Warnings = append(l.Warnings, msg)
	l.mu.Unlock()
}

// Errorf logs at ERROR and records the message.
func (l *Logger) Errorf(format string, args ...any) {
	msg := l.log("ERROR", true, format, args...)
	l.mu.Lock()
	l.Errors = append(l.Errors, msg)
	l.mu.Unlock()
}

// Output is the writer for command output (cloud-init-output.log), redacted.
func (l *Logger) Output() io.Writer {
	return redactWriter{l}
}

type redactWriter struct{ l *Logger }

func (r redactWriter) Write(p []byte) (int, error) {
	r.l.mu.Lock()
	defer r.l.mu.Unlock()
	if _, err := io.WriteString(r.l.output, r.l.redactLocked(string(p))); err != nil {
		return 0, err
	}
	return len(p), nil
}

// SetConsole replaces the console writer (tests).
func (l *Logger) SetConsole(w io.Writer) { l.console = w }

// SetOutput replaces the command-output writer (tests).
func (l *Logger) SetOutput(w io.Writer) { l.output = w }

// SetNow replaces the clock (tests).
func (l *Logger) SetNow(f func() time.Time) { l.now = f }
