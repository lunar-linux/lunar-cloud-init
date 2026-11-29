// Package runner executes system tools behind an interface so modules can be
// tested without touching the host.
package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
)

// Cmd is one command invocation.
type Cmd struct {
	Name  string
	Args  []string
	Stdin []byte
	// Secret marks Stdin as sensitive: it is never logged or recorded verbatim.
	Secret bool
}

// String renders the command for logs (stdin is never included).
func (c Cmd) String() string {
	return strings.TrimSpace(c.Name + " " + strings.Join(c.Args, " "))
}

// Result is the outcome of a command.
type Result struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
}

// Runner runs commands.
type Runner interface {
	Run(ctx context.Context, c Cmd) (Result, error)
}

// ExitError is returned when a command exits non-zero.
type ExitError struct {
	Cmd    Cmd
	Result Result
}

func (e *ExitError) Error() string {
	msg := strings.TrimSpace(string(e.Result.Stderr))
	if msg == "" {
		msg = strings.TrimSpace(string(e.Result.Stdout))
	}
	return fmt.Sprintf("%s: exit status %d: %s", e.Cmd.Name, e.Result.ExitCode, msg)
}

// Exec runs real commands on the host.
type Exec struct{}

// Run executes c; a non-zero exit yields an *ExitError.
func (Exec) Run(ctx context.Context, c Cmd) (Result, error) {
	cmd := exec.CommandContext(ctx, c.Name, c.Args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if c.Stdin != nil {
		cmd.Stdin = bytes.NewReader(c.Stdin)
	}
	err := cmd.Run()
	res := Result{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		res.ExitCode = ee.ExitCode()
		return res, &ExitError{Cmd: c, Result: res}
	}
	return res, err
}

// Fake records commands and returns canned results; used in tests.
type Fake struct {
	mu    sync.Mutex
	Calls []Cmd
	// Results maps a command prefix ("name" or "name arg1 ...") to its
	// result. The longest matching prefix wins.
	Results map[string]Result
	// Hook, if set, can answer a command itself (ok=true).
	Hook func(c Cmd) (res Result, err error, ok bool)
}

// Run records c and returns the configured result.
func (f *Fake) Run(_ context.Context, c Cmd) (Result, error) {
	f.mu.Lock()
	rec := c
	if rec.Secret {
		rec.Stdin = []byte("<secret>")
	}
	f.Calls = append(f.Calls, rec)
	f.mu.Unlock()
	if f.Hook != nil {
		if res, err, ok := f.Hook(c); ok {
			return res, err
		}
	}
	full := c.String()
	best, found := "", false
	for k := range f.Results {
		if (full == k || strings.HasPrefix(full, k+" ")) && len(k) >= len(best) {
			best, found = k, true
		}
	}
	if !found {
		return Result{}, nil
	}
	res := f.Results[best]
	if res.ExitCode != 0 {
		return res, &ExitError{Cmd: c, Result: res}
	}
	return res, nil
}

// Commands returns the recorded command lines, with stdin appended after "<<<".
func (f *Fake) Commands() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.Calls))
	for _, c := range f.Calls {
		s := c.String()
		if c.Stdin != nil {
			s += " <<< " + strings.TrimSpace(string(c.Stdin))
		}
		out = append(out, s)
	}
	return out
}
