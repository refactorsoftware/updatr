package main

// Handing the admin password to sudo through SUDO_ASKPASS.
//
// Caching alone isn't enough: Homebrew's own sudo calls don't reuse the
// cached credentials of the terminal (seen with Homebrew 7 upgrading casks
// that install .pkg files). So when a task will need the password, updatr
// asks for it once, checks it with sudo, and for the rest of the run points
// SUDO_ASKPASS at a small helper. sudo only runs the helper when it actually
// needs a password; Homebrew passes `-A` whenever SUDO_ASKPASS is set.
//
// The helper gets the password from this process over a Unix socket in a
// private (0700) temporary directory. The password is never put in an
// environment variable, a command line or a file, and it's wiped from memory
// and the directory removed when the run ends.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/term"
)

const askpassFlag = "--askpass"

var errInterrupted = errors.New("interrupted")

// acquireSudo asks for the admin password, checks it, and makes it available
// to sudo for the rest of the run. The returned function undoes all of it.
func acquireSudo(need []string, interruptCh <-chan struct{}) (stop func()) {
	noop := func() {}
	names := strings.Join(need, ", ")

	if !isTerminal(os.Stdin) {
		fmt.Printf("%sNo terminal to ask on; %s may fail when it needs the password.%s\n", yellow, names, reset)
		return noop
	}
	// Passwordless sudo (NOPASSWD in sudoers): nothing to ask for.
	if exec.Command("sudo", "-n", "-k", "true").Run() == nil {
		return noop
	}

	name := "your user"
	if u, err := user.Current(); err == nil {
		name = u.Username
	}

	var pw []byte
	for attempt := 1; attempt <= 3 && pw == nil; attempt++ {
		p, err := readPassword(fmt.Sprintf("Admin password for %s: ", name), interruptCh)
		switch {
		case errors.Is(err, errInterrupted):
			return noop
		case err != nil:
			fmt.Printf("%sCouldn't read the password (%v); %s may stop to ask or fail.%s\n", yellow, err, names, reset)
			return noop
		case len(p) == 0:
			fmt.Printf("%sNo password given; %s may stop to ask or fail.%s\n", yellow, names, reset)
			return noop
		}
		// -k: check this password, not whatever sudo has cached.
		if sudoWithPassword(p, "-k", "-S", "-p", "", "true") == nil {
			pw = p
		} else {
			wipe(p)
			if attempt < 3 {
				fmt.Println("Sorry, try again.")
			}
		}
	}
	if pw == nil {
		fmt.Printf("%sIncorrect password; %s may stop to ask or fail.%s\n", yellow, names, reset)
		return noop
	}
	// Cache it too, for plain `sudo` calls in tasks.
	sudoWithPassword(pw, "-S", "-p", "", "-v")

	srv, err := startAskpass(pw)
	if err != nil {
		fmt.Printf("%sCouldn't set up the password handoff (%v); %s may ask again.%s\n", yellow, err, names, reset)
	} else {
		fmt.Printf("%sPassword accepted. updatr will give it to sudo when asked, until this run ends.%s\n", dim, reset)
	}

	// sudo forgets cached credentials after a few minutes; refresh until done.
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

	return func() {
		close(done)
		if srv != nil {
			srv.close()
		}
		wipe(pw)
	}
}

// readPassword reads a line from the terminal without echoing it. Ctrl-C
// abandons the read and puts the terminal back the way it was.
func readPassword(prompt string, interruptCh <-chan struct{}) ([]byte, error) {
	fd := int(os.Stdin.Fd())
	state, err := term.GetState(fd)
	if err != nil {
		return nil, err
	}
	fmt.Fprint(os.Stderr, prompt)
	type result struct {
		b   []byte
		err error
	}
	ch := make(chan result, 1)
	go func() {
		b, err := term.ReadPassword(fd)
		ch <- result{b, err}
	}()
	select {
	case r := <-ch:
		fmt.Fprintln(os.Stderr)
		return r.b, r.err
	case <-interruptCh:
		term.Restore(fd, state)
		fmt.Fprintln(os.Stderr)
		return nil, errInterrupted
	}
}

// sudoWithPassword runs sudo with the password on its stdin (-S).
func sudoWithPassword(pw []byte, args ...string) error {
	in := make([]byte, 0, len(pw)+1)
	in = append(append(in, pw...), '\n')
	defer wipe(in)
	cmd := exec.Command("sudo", args...)
	cmd.Stdin = bytes.NewReader(in)
	return cmd.Run() // stdout/stderr discarded: no "Sorry, try again." noise
}

type askpassServer struct {
	dir  string
	ln   net.Listener
	pw   []byte
	mu   sync.Mutex
	prev *string // SUDO_ASKPASS before we set it
}

// startAskpass serves pw on a Unix socket and sets SUDO_ASKPASS to a helper
// script that fetches it.
func startAskpass(pw []byte) (*askpassServer, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "updatr-") // created 0700
	if err != nil {
		return nil, err
	}
	s := &askpassServer{dir: dir, pw: append([]byte(nil), pw...)}
	if v, ok := os.LookupEnv("SUDO_ASKPASS"); ok {
		s.prev = &v
	}
	sock := filepath.Join(dir, "s")
	if s.ln, err = net.Listen("unix", sock); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	os.Chmod(sock, 0o600)
	script := filepath.Join(dir, "askpass")
	body := "#!/bin/sh\nexec " + shQuote(exe) + " " + askpassFlag + " " + shQuote(sock) + "\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		s.close()
		return nil, err
	}
	go s.serve()
	os.Setenv("SUDO_ASKPASS", script)
	return s, nil
}

func (s *askpassServer) serve() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return // listener closed
		}
		s.mu.Lock()
		out := append(append(make([]byte, 0, len(s.pw)+1), s.pw...), '\n')
		s.mu.Unlock()
		conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		conn.Write(out)
		wipe(out)
		conn.Close()
	}
}

func (s *askpassServer) close() {
	s.ln.Close()
	os.RemoveAll(s.dir)
	s.mu.Lock()
	wipe(s.pw)
	s.mu.Unlock()
	if s.prev != nil {
		os.Setenv("SUDO_ASKPASS", *s.prev)
	} else {
		os.Unsetenv("SUDO_ASKPASS")
	}
}

// askpassClient is the helper side: `updatr --askpass SOCKET [prompt]`, run
// by sudo. It prints the password it gets from the running updatr.
func askpassClient(sock string) int {
	conn, err := net.DialTimeout("unix", sock, 5*time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, "updatr askpass:", err)
		return 1
	}
	defer conn.Close()
	n, err := io.Copy(os.Stdout, conn)
	if err != nil || n == 0 {
		return 1
	}
	return 0
}

func isTerminal(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }

func wipe(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
