package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/term"
)

// prepareSudo runs the sudo_if checks of the selected tasks before anything
// else runs. If any check says a password will be needed, it asks for it once
// now, while the user is likely still at the keyboard, and keeps sudo's
// cached credentials fresh until the returned stop function is called.
func prepareSudo(tasks []Task, shell string, dryRun bool, interrupted *atomic.Bool) (stop func()) {
	noop := func() {}
	var need []string
	for _, t := range tasks {
		if t.SudoIf == "" || interrupted.Load() {
			continue
		}
		if _, ok := t.installed(); !ok {
			continue // runTask reports the skip
		}
		if dryRun {
			fmt.Printf("%swould check whether %s needs your admin password: %s%s\n", dim, t.Name, t.SudoIf, reset)
			continue
		}
		fmt.Printf("%s==> %s: checking whether your admin password will be needed%s\n", bold, t.Name, reset)
		cmd := exec.Command(shell, "-c", selfRef(t.SudoIf))
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		cmd.Env = taskEnv(t)
		cmd.Dir = expandHome(expandWith(t.Dir, t.Env))
		err := cmd.Run()
		if interrupted.Load() {
			return noop
		}
		code := 0
		if err != nil {
			code = -1
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			}
		}
		switch code {
		case 0:
			need = append(need, t.Name)
		case 1:
			fmt.Printf("%snot needed%s\n", dim, reset)
		default:
			fmt.Printf("%scheck failed (%v); not asking for a password. %s may stop to ask during its run.%s\n", yellow, err, t.Name, reset)
		}
	}
	if len(need) == 0 {
		return noop
	}

	fmt.Printf("\n%s%s will need your admin password. Asking now so the run isn't held up later.%s\n",
		bold, strings.Join(need, ", "), reset)
	if !isTerminal(os.Stdin) {
		fmt.Printf("%sNo terminal to ask on; %s may fail when it needs the password.%s\n", yellow, strings.Join(need, ", "), reset)
		return noop
	}
	v := exec.Command("sudo", "-v")
	v.Stdin, v.Stdout, v.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := v.Run(); err != nil {
		if !interrupted.Load() {
			fmt.Printf("%sNo password given; %s may stop to ask again or fail.%s\n", yellow, strings.Join(need, ", "), reset)
		}
		return noop
	}

	// sudo forgets the password after a few minutes; refresh it until done.
	done := make(chan struct{})
	go func() {
		tick := time.NewTicker(60 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				exec.Command("sudo", "-n", "-v").Run()
			}
		}
	}()
	return func() { close(done) }
}

// selfRef points a leading "updatr" at this binary, so built-in checks
// like `updatr --brew-needs-sudo` work even when updatr isn't on PATH.
func selfRef(cmd string) string {
	rest, ok := strings.CutPrefix(cmd, "updatr ")
	if !ok {
		return cmd
	}
	exe, err := os.Executable()
	if err != nil {
		return cmd
	}
	return "'" + strings.ReplaceAll(exe, "'", `'\''`) + "' " + rest
}

func isTerminal(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }

// brewNeedsSudo implements `updatr --brew-needs-sudo`. It refreshes Homebrew,
// then exits 0 if any outdated cask installs or removes a macOS installer
// package (or otherwise runs as root), 1 if none do, and 2 on error.
func brewNeedsSudo() int {
	brew := func(args ...string) ([]byte, error) {
		cmd := exec.Command("brew", args...)
		cmd.Stderr = os.Stderr
		return cmd.Output()
	}
	upd := exec.Command("brew", "update", "--quiet")
	upd.Stdout, upd.Stderr = os.Stderr, os.Stderr
	if err := upd.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "brew update failed:", err)
		return 2
	}

	out, err := brew("outdated", "--cask", "--json=v2")
	if err != nil {
		return 2
	}
	var outdated struct {
		Casks []struct {
			Name string `json:"name"`
		} `json:"casks"`
	}
	if err := json.Unmarshal(out, &outdated); err != nil {
		fmt.Fprintln(os.Stderr, "reading brew outdated:", err)
		return 2
	}
	if len(outdated.Casks) == 0 {
		return 1
	}

	args := []string{"info", "--cask", "--json=v2"}
	for _, c := range outdated.Casks {
		args = append(args, c.Name)
	}
	if out, err = brew(args...); err != nil {
		return 2
	}
	var info struct {
		Casks []struct {
			Token     string                       `json:"token"`
			Artifacts []map[string]json.RawMessage `json:"artifacts"`
		} `json:"casks"`
	}
	if err := json.Unmarshal(out, &info); err != nil {
		fmt.Fprintln(os.Stderr, "reading brew info:", err)
		return 2
	}

	var need []string
	for _, c := range info.Casks {
		if caskNeedsSudo(c.Artifacts) {
			need = append(need, c.Token)
		}
	}
	if len(need) == 0 {
		return 1
	}
	fmt.Printf("Homebrew needs your admin password to upgrade: %s\n", strings.Join(need, ", "))
	return 0
}

// caskNeedsSudo reports whether upgrading a cask with these artifacts makes
// Homebrew call sudo: installing a .pkg, forgetting a package receipt or
// removing a kernel extension on uninstall, or an installer script marked sudo.
func caskNeedsSudo(artifacts []map[string]json.RawMessage) bool {
	// brew pretty-prints its JSON; compact it so the substring checks hold.
	compact := func(raw json.RawMessage) string {
		var buf bytes.Buffer
		if json.Compact(&buf, raw) != nil {
			return ""
		}
		return buf.String()
	}
	for _, a := range artifacts {
		if _, ok := a["pkg"]; ok {
			return true
		}
		if raw, ok := a["uninstall"]; ok {
			s := compact(raw)
			if strings.Contains(s, `"pkgutil":`) || strings.Contains(s, `"kext":`) {
				return true
			}
		}
		if raw, ok := a["installer"]; ok && strings.Contains(compact(raw), `"sudo":true`) {
			return true
		}
	}
	return false
}
