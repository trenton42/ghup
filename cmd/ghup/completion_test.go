package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alecthomas/kong"
)

func newTestAppModel(t *testing.T) *kong.Application {
	t.Helper()
	var cli CLI
	parser, err := kong.New(&cli,
		kong.Name("ghup"),
		kong.Description("GitHub Releases raw binary updater for Linux"),
	)
	if err != nil {
		t.Fatalf("kong.New failed: %v", err)
	}
	return parser.Model
}

func TestCompletionCmd_GeneratesAllShells(t *testing.T) {
	model := newTestAppModel(t)

	for _, shell := range []string{"bash", "zsh", "fish"} {
		t.Run(shell, func(t *testing.T) {
			var outBuf bytes.Buffer
			ui := &UI{NoColor: true, Out: &outBuf, Err: &outBuf}
			globals := &Globals{UI: ui, Model: model}

			cmd := CompletionCmd{Shell: shell}
			if err := cmd.Run(globals); err != nil {
				t.Fatalf("CompletionCmd(%s) failed: %v", shell, err)
			}

			script := outBuf.String()
			flagPrefix := "--"
			if shell == "fish" {
				flagPrefix = "-l "
			}
			for _, expected := range []string{
				"refresh",
				"status",
				"list",
				"upgrade",
				"update",
				"match",
				"add",
				"import-stew",
				"completion",
				flagPrefix + "config",
				flagPrefix + "dry-run",
				flagPrefix + "force",
				flagPrefix + "version",
				flagPrefix + "max-age",
				"__complete apps",
			} {
				if !strings.Contains(script, expected) {
					t.Errorf("%s completion missing %q", shell, expected)
				}
			}

			// Hidden __complete must only appear as the internal helper call, not as a user subcommand
			if shell == "fish" && strings.Contains(script, "-a '__complete'") {
				t.Errorf("fish completion should not expose hidden __complete subcommand")
			}
		})
	}
}

func TestCompletionCmd_ShellSyntaxAndBehavior(t *testing.T) {
	model := newTestAppModel(t)

	if bashPath, err := exec.LookPath("bash"); err == nil {
		var outBuf bytes.Buffer
		if err := GenerateCompletion(model, "bash", &outBuf); err != nil {
			t.Fatalf("GenerateCompletion(bash) failed: %v", err)
		}
		scriptFile := filepath.Join(t.TempDir(), "ghup.bash")
		if err := os.WriteFile(scriptFile, outBuf.Bytes(), 0644); err != nil {
			t.Fatal(err)
		}

		if out, err := exec.Command(bashPath, "-n", scriptFile).CombinedOutput(); err != nil {
			t.Fatalf("bash -n failed: %v\n%s", err, out)
		}

		// Smoke test _ghup completion function in bash
		smoke := `
source "$1"
COMP_WORDS=(ghup "")
COMP_CWORD=1
_ghup
printf '%s\n' "${COMPREPLY[@]}"
echo "---"
COMP_WORDS=(ghup upgrade --)
COMP_CWORD=2
_ghup
printf '%s\n' "${COMPREPLY[@]}"
echo "---"
COMP_WORDS=(ghup completion "")
COMP_CWORD=2
_ghup
printf '%s\n' "${COMPREPLY[@]}"
`
		out, err := exec.Command(bashPath, "-c", smoke, "bash", scriptFile).CombinedOutput()
		if err != nil {
			t.Fatalf("bash smoke test failed: %v\n%s", err, out)
		}
		parts := strings.Split(string(out), "---\n")
		if len(parts) != 3 {
			t.Fatalf("unexpected smoke output:\n%s", out)
		}
		if !strings.Contains(parts[0], "upgrade") || !strings.Contains(parts[0], "list") || !strings.Contains(parts[0], "completion") {
			t.Errorf("top-level bash completions missing expected commands:\n%s", parts[0])
		}
		if strings.Contains(parts[0], "__complete") {
			t.Errorf("top-level bash completions should not include __complete:\n%s", parts[0])
		}
		if !strings.Contains(parts[1], "--dry-run") || !strings.Contains(parts[1], "--force") || !strings.Contains(parts[1], "--config") {
			t.Errorf("upgrade flag completions missing expected flags:\n%s", parts[1])
		}
		if !strings.Contains(parts[2], "zsh") || !strings.Contains(parts[2], "bash") || !strings.Contains(parts[2], "fish") {
			t.Errorf("completion shell completions missing expected shells:\n%s", parts[2])
		}
	}

	if zshPath, err := exec.LookPath("zsh"); err == nil {
		var outBuf bytes.Buffer
		if err := GenerateCompletion(model, "zsh", &outBuf); err != nil {
			t.Fatalf("GenerateCompletion(zsh) failed: %v", err)
		}
		scriptFile := filepath.Join(t.TempDir(), "_ghup")
		if err := os.WriteFile(scriptFile, outBuf.Bytes(), 0644); err != nil {
			t.Fatal(err)
		}

		if out, err := exec.Command(zshPath, "-n", scriptFile).CombinedOutput(); err != nil {
			t.Fatalf("zsh -n failed: %v\n%s", err, out)
		}

		// Verify compinit + sourcing works without errors in zsh
		smoke := `
autoload -Uz compinit
compinit -d "$1/zcompdump"
source "$2"
type _ghup >/dev/null
echo "ok:$_comps[ghup]"
`
		out, err := exec.Command(zshPath, "-c", smoke, "zsh", t.TempDir(), scriptFile).CombinedOutput()
		if err != nil {
			t.Fatalf("zsh compinit/source failed: %v\n%s", err, out)
		}
		if strings.TrimSpace(string(out)) != "ok:_ghup" {
			t.Errorf("expected _comps[ghup]=_ghup, got %q", string(out))
		}
	}
}

func TestCompleteCmd_Apps(t *testing.T) {
	tmpDir := t.TempDir()
	cfgFile := filepath.Join(tmpDir, "config.yaml")
	cfgContent := `
apps:
  - name: sops
    repo: getsops/sops
    asset_pattern: 'sops'
  - name: ripgrep
    repo: BurntSushi/ripgrep
    asset_pattern: 'rg'
`
	if err := os.WriteFile(cfgFile, []byte(cfgContent), 0644); err != nil {
		t.Fatal(err)
	}

	var outBuf, errBuf bytes.Buffer
	ui := &UI{NoColor: true, Out: &outBuf, Err: &errBuf}
	globals := &Globals{Config: cfgFile, UI: ui}

	cmd := CompleteCmd{Kind: "apps"}
	if err := cmd.Run(globals); err != nil {
		t.Fatalf("CompleteCmd failed: %v", err)
	}

	got := strings.TrimSpace(outBuf.String())
	if got != "sops\nripgrep" {
		t.Errorf("expected %q, got %q", "sops\nripgrep", got)
	}

	// Missing config file should fail silently (no error, empty output)
	outBuf.Reset()
	errBuf.Reset()
	globalsMissing := &Globals{Config: filepath.Join(tmpDir, "nonexistent.yaml"), UI: ui}
	if err := cmd.Run(globalsMissing); err != nil {
		t.Fatalf("CompleteCmd should not return error on missing config, got: %v", err)
	}
	if outBuf.Len() != 0 || errBuf.Len() != 0 {
		t.Errorf("expected empty output on missing config, got out=%q err=%q", outBuf.String(), errBuf.String())
	}
}
