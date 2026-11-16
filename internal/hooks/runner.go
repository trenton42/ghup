package hooks

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

type HookEnv struct {
	Name       string
	Repo       string
	OldVersion string
	NewVersion string
	BinaryPath string
	Asset      string
}

// PrefixedWriter prefixes every line written to out with a given prefix.
type PrefixedWriter struct {
	mu     sync.Mutex
	prefix []byte
	out    io.Writer
	buf    bytes.Buffer
}

func NewPrefixedWriter(out io.Writer, prefix string) *PrefixedWriter {
	return &PrefixedWriter{
		prefix: []byte(prefix),
		out:    out,
	}
}

func (w *PrefixedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	n := len(p)
	w.buf.Write(p)

	for {
		line, err := w.buf.ReadBytes('\n')
		if err != nil {
			// Incomplete line, put it back into buffer
			w.buf.Write(line)
			break
		}
		// Write prefix followed by line
		if _, err := w.out.Write(w.prefix); err != nil {
			return n, err
		}
		if _, err := w.out.Write(line); err != nil {
			return n, err
		}
	}

	return n, nil
}

// Flush writes any remaining buffered bytes with the prefix.
func (w *PrefixedWriter) Flush() error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.buf.Len() > 0 {
		line := w.buf.Bytes()
		w.buf.Reset()
		if _, err := w.out.Write(w.prefix); err != nil {
			return err
		}
		if _, err := w.out.Write(line); err != nil {
			return err
		}
		if !bytes.HasSuffix(line, []byte("\n")) {
			if _, err := w.out.Write([]byte("\n")); err != nil {
				return err
			}
		}
	}
	return nil
}

// RunHooks executes a sequence of shell commands with the specified environment and timeout.
func RunHooks(ctx context.Context, commands []string, hookType string, env HookEnv, timeout time.Duration, out io.Writer) error {
	if len(commands) == 0 {
		return nil
	}
	if out == nil {
		out = os.Stdout
	}
	if timeout <= 0 {
		timeout = 60 * time.Second
	}

	prefix := fmt.Sprintf("[%s %s] ", env.Name, hookType)
	pw := NewPrefixedWriter(out, prefix)
	defer pw.Flush()

	baseEnv := os.Environ()
	customEnv := []string{
		fmt.Sprintf("GHUP_NAME=%s", env.Name),
		fmt.Sprintf("GHUP_REPO=%s", env.Repo),
		fmt.Sprintf("GHUP_OLD_VERSION=%s", env.OldVersion),
		fmt.Sprintf("GHUP_NEW_VERSION=%s", env.NewVersion),
		fmt.Sprintf("GHUP_BINARY_PATH=%s", env.BinaryPath),
		fmt.Sprintf("GHUP_ASSET=%s", env.Asset),
	}
	hookEnv := append(baseEnv, customEnv...)

	for i, cmdStr := range commands {
		hookCtx, cancel := context.WithTimeout(ctx, timeout)

		cmd := exec.CommandContext(hookCtx, "sh", "-c", cmdStr)
		cmd.Env = hookEnv
		cmd.Stdout = pw
		cmd.Stderr = pw
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error {
			if cmd.Process != nil && cmd.Process.Pid > 0 {
				return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			}
			return nil
		}

		err := cmd.Run()
		cancel()

		if err != nil {
			_ = pw.Flush()
			if errorsIsTimeout(hookCtx.Err()) {
				return fmt.Errorf("hook %d (%q) timed out after %v", i+1, cmdStr, timeout)
			}
			return fmt.Errorf("hook %d (%q) failed: %w", i+1, cmdStr, err)
		}
	}

	return nil
}

func errorsIsTimeout(err error) bool {
	return err == context.DeadlineExceeded
}
