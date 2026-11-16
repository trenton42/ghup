package hooks

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

func TestRunHooks_SuccessWithEnv(t *testing.T) {
	var buf bytes.Buffer
	env := HookEnv{
		Name:       "mytool",
		Repo:       "owner/mytool",
		OldVersion: "1.0.0",
		NewVersion: "2.0.0",
		BinaryPath: "/bin/mytool",
		Asset:      "mytool-linux",
	}

	cmds := []string{
		"echo old=$GHUP_OLD_VERSION new=$GHUP_NEW_VERSION",
		"echo bin=$GHUP_BINARY_PATH",
	}

	err := RunHooks(context.Background(), cmds, "pre_update", env, 5*time.Second, &buf)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	out := buf.String()
	if !strings.Contains(out, "[mytool pre_update] old=1.0.0 new=2.0.0") {
		t.Errorf("missing expected prefixed line 1, got:\n%s", out)
	}
	if !strings.Contains(out, "[mytool pre_update] bin=/bin/mytool") {
		t.Errorf("missing expected prefixed line 2, got:\n%s", out)
	}
}

func TestRunHooks_FailureStopsExecution(t *testing.T) {
	var buf bytes.Buffer
	env := HookEnv{Name: "mytool"}

	cmds := []string{
		"echo step 1",
		"false",
		"echo step 3",
	}

	err := RunHooks(context.Background(), cmds, "pre_update", env, 5*time.Second, &buf)
	if err == nil {
		t.Fatalf("expected error from false command, got nil")
	}

	out := buf.String()
	if !strings.Contains(out, "step 1") {
		t.Errorf("expected step 1 in output, got: %s", out)
	}
	if strings.Contains(out, "step 3") {
		t.Errorf("step 3 should not have run, got: %s", out)
	}
}

func TestRunHooks_Timeout(t *testing.T) {
	var buf bytes.Buffer
	env := HookEnv{Name: "mytool"}

	cmds := []string{
		"sleep 2",
	}

	start := time.Now()
	err := RunHooks(context.Background(), cmds, "pre_update", env, 100*time.Millisecond, &buf)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatalf("expected timeout error, got nil")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Errorf("expected timeout error message, got: %v", err)
	}
	if elapsed > 1500*time.Millisecond {
		t.Errorf("hook took too long to terminate: %v", elapsed)
	}
}
