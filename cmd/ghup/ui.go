package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type UI struct {
	NoColor bool
	Verbose bool
	Out     io.Writer
	Err     io.Writer
}

func NewUI(noColor, verbose bool) *UI {
	if os.Getenv("NO_COLOR") != "" {
		noColor = true
	}
	if fi, err := os.Stdout.Stat(); err == nil {
		if (fi.Mode() & os.ModeCharDevice) == 0 {
			noColor = true
		}
	}
	return &UI{
		NoColor: noColor,
		Verbose: verbose,
		Out:     os.Stdout,
		Err:     os.Stderr,
	}
}

func (u *UI) Red(s string) string {
	if u.NoColor {
		return s
	}
	return "\033[31m" + s + "\033[0m"
}

func (u *UI) Green(s string) string {
	if u.NoColor {
		return s
	}
	return "\033[32m" + s + "\033[0m"
}

func (u *UI) Yellow(s string) string {
	if u.NoColor {
		return s
	}
	return "\033[33m" + s + "\033[0m"
}

func (u *UI) Cyan(s string) string {
	if u.NoColor {
		return s
	}
	return "\033[36m" + s + "\033[0m"
}

func (u *UI) Bold(s string) string {
	if u.NoColor {
		return s
	}
	return "\033[1m" + s + "\033[0m"
}

func (u *UI) Dim(s string) string {
	if u.NoColor {
		return s
	}
	return "\033[2m" + s + "\033[0m"
}

func (u *UI) Zebra(s string) string {
	if u.NoColor {
		return s
	}
	bgCode := "\033[48;5;236m"
	if isLightTerminal() {
		bgCode = "\033[48;5;254m"
	}
	styled := strings.ReplaceAll(s, "\033[0m", "\033[0m"+bgCode)
	return bgCode + styled + "\033[0m"
}

func isLightTerminal() bool {
	fgbg := os.Getenv("COLORFGBG")
	if fgbg == "" {
		return false
	}
	parts := strings.Split(fgbg, ";")
	if len(parts) >= 2 {
		bgStr := parts[len(parts)-1]
		if bgNum, err := strconv.Atoi(bgStr); err == nil {
			return bgNum == 7 || bgNum >= 11
		}
	}
	return false
}

func (u *UI) LogVerbose(format string, args ...any) {
	if u.Verbose {
		fmt.Fprintf(u.Err, "[verbose] "+format+"\n", args...)
	}
}

func (u *UI) CheckPathWarning(installDir string) {
	pathEnv := os.Getenv("PATH")
	if pathEnv == "" {
		return
	}
	cleanInstallDir := filepath.Clean(installDir)
	entries := filepath.SplitList(pathEnv)
	for _, entry := range entries {
		if filepath.Clean(entry) == cleanInstallDir {
			return
		}
	}
	fmt.Fprintf(u.Err, "%s: default install directory %q is not in $PATH\n", u.Yellow("warning"), cleanInstallDir)
}
