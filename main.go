// updatr runs the update commands listed in a TOML config file.
package main

import (
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/BurntSushi/toml"
)

//go:embed default_config.toml
var defaultConfig string

var version = "dev"

type Task struct {
	Name     string            `toml:"name"`
	Commands []string          `toml:"commands"`
	Requires string            `toml:"requires"`
	Enabled  *bool             `toml:"enabled"`
	Dir      string            `toml:"dir"`
	Env      map[string]string `toml:"env"`
	SudoIf   string            `toml:"sudo_if"`
}

func (t Task) enabled() bool { return t.Enabled == nil || *t.Enabled }

type Config struct {
	Shell string            `toml:"shell"`
	Env   map[string]string `toml:"env"`
	Tasks []Task            `toml:"task"`
}

type result struct {
	status string // OK, FAIL, SKIP
	name   string
	detail string
	dur    time.Duration
}

var (
	bold, green, red, yellow, dim, reset string
)

func initColors() {
	if !isTerminal(os.Stdout) || os.Getenv("NO_COLOR") != "" {
		return
	}
	bold, green, red, yellow, dim, reset = "\x1b[1m", "\x1b[32m", "\x1b[31m", "\x1b[33m", "\x1b[2m", "\x1b[0m"
}

func defaultConfigPath() string {
	if p := os.Getenv("UPDATR_CONFIG"); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".updatr.toml"
	}
	return filepath.Join(home, ".updatr.toml")
}

// listFlag collects repeatable, comma-separated flag values.
type listFlag []string

func (l *listFlag) String() string { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error {
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			*l = append(*l, s)
		}
	}
	return nil
}

func main() {
	os.Exit(run())
}

func run() int {
	// sudo runs us as its SUDO_ASKPASS helper: `updatr --askpass SOCKET prompt`.
	if len(os.Args) >= 3 && os.Args[1] == askpassFlag {
		return askpassClient(os.Args[2])
	}
	initColors()

	var (
		cfgPath = flag.String("config", defaultConfigPath(), "path to config file (env: UPDATR_CONFIG)")
		list    = flag.Bool("list", false, "list tasks and exit")
		all     = flag.Bool("all", false, "run all tasks, including disabled ones")
		dryRun  = flag.Bool("dry-run", false, "print commands without running them")
		initCfg = flag.Bool("init", false, "write the default config file and exit")
		force   = flag.Bool("force", false, "with --init, overwrite an existing config")
		showVer = flag.Bool("version", false, "print version and exit")
		brewChk = flag.Bool("brew-needs-sudo", false, "for sudo_if: exit 0 if a pending Homebrew upgrade needs your admin password")
		with    listFlag
		skip    listFlag
	)
	flag.Var(&with, "with", "also run these tasks (even if disabled); repeatable or comma-separated")
	flag.Var(&skip, "skip", "skip these tasks; repeatable or comma-separated")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, `Usage: updatr [flags] [task ...]

Runs the update tasks defined in %s.
With no task names, every enabled task runs. With task names, only those run.

Flags:
`, *cfgPath)
		flag.PrintDefaults()
	}
	// Allow flags and task names in any order: updatr brew --dry-run
	var names []string
	args := os.Args[1:]
	for {
		flag.CommandLine.Parse(args)
		args = flag.Args()
		if len(args) == 0 {
			break
		}
		if args[0] == "--" {
			names = append(names, args[1:]...)
			break
		}
		names = append(names, args[0])
		args = args[1:]
	}

	if *brewChk {
		return brewNeedsSudo()
	}

	if *showVer {
		fmt.Println("updatr", version)
		return 0
	}

	if *initCfg {
		return writeDefault(*cfgPath, *force)
	}

	if _, err := os.Stat(*cfgPath); errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(os.Stderr, "%sNo config found; creating one at %s%s\n", yellow, *cfgPath, reset)
		if rc := writeDefault(*cfgPath, false); rc != 0 {
			return rc
		}
		fmt.Fprintln(os.Stderr, "Add your update tasks to it (there's a commented example inside), then run updatr again.")
		return 0
	}

	cfg, err := loadConfig(*cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "updatr: %v\n", err)
		return 2
	}

	if *list {
		printList(cfg)
		return 0
	}

	tasks, err := selectTasks(cfg.Tasks, names, with, skip, *all)
	if err != nil {
		fmt.Fprintf(os.Stderr, "updatr: %v\n", err)
		return 2
	}
	if len(tasks) == 0 {
		if len(cfg.Tasks) == 0 {
			fmt.Fprintf(os.Stderr, "updatr: no tasks configured; add some to %s\n", *cfgPath)
		} else {
			fmt.Fprintln(os.Stderr, "updatr: no tasks to run")
		}
		return 0
	}

	// Apply global env to our own process so `requires` checks and child
	// processes both see it.
	for _, k := range sortedKeys(cfg.Env) {
		os.Setenv(k, expand(cfg.Env[k]))
	}

	shell := cfg.Shell
	if shell == "" {
		shell = os.Getenv("SHELL")
	}
	if shell == "" {
		shell = "/bin/sh"
	}

	// Let Ctrl-C reach the child (same process group) and then stop the run.
	var interrupted atomic.Bool
	interruptCh := make(chan struct{})
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	go func() {
		for range sigs {
			if !interrupted.Swap(true) {
				close(interruptCh)
			}
		}
	}()

	stopSudo := prepareSudo(tasks, shell, *dryRun, &interrupted, interruptCh)
	defer stopSudo()

	var results []result
	failed := false
	for _, t := range tasks {
		if interrupted.Load() {
			results = append(results, result{"SKIP", t.Name, "interrupted", 0})
			continue
		}
		r := runTask(t, shell, *dryRun, &interrupted)
		if r.status == "FAIL" {
			failed = true
		}
		results = append(results, r)
	}

	printSummary(results)
	if interrupted.Load() {
		return 130
	}
	if failed {
		return 1
	}
	return 0
}

func writeDefault(path string, force bool) int {
	if !force {
		if _, err := os.Stat(path); err == nil {
			fmt.Fprintf(os.Stderr, "updatr: %s already exists (use --force to overwrite)\n", path)
			return 1
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "updatr: %v\n", err)
		return 1
	}
	if err := os.WriteFile(path, []byte(defaultConfig), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "updatr: %v\n", err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "Wrote %s\n", path)
	return 0
}

func loadConfig(path string) (*Config, error) {
	var cfg Config
	md, err := toml.DecodeFile(path, &cfg)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	if undec := md.Undecoded(); len(undec) > 0 {
		keys := make([]string, len(undec))
		for i, k := range undec {
			keys[i] = k.String()
		}
		return nil, fmt.Errorf("%s: unknown keys: %s", path, strings.Join(keys, ", "))
	}
	seen := map[string]bool{}
	for i, t := range cfg.Tasks {
		if t.Name == "" {
			return nil, fmt.Errorf("%s: task #%d has no name", path, i+1)
		}
		if seen[t.Name] {
			return nil, fmt.Errorf("%s: duplicate task name %q", path, t.Name)
		}
		seen[t.Name] = true
		if len(t.Commands) == 0 {
			return nil, fmt.Errorf("%s: task %q has no commands", path, t.Name)
		}
	}
	return &cfg, nil
}

func selectTasks(tasks []Task, only, with, skip []string, all bool) ([]Task, error) {
	byName := map[string]bool{}
	for _, t := range tasks {
		byName[t.Name] = true
	}
	for _, group := range [][]string{only, with, skip} {
		for _, n := range group {
			if !byName[n] {
				return nil, fmt.Errorf("unknown task %q (see updatr --list)", n)
			}
		}
	}
	in := func(list []string, n string) bool {
		for _, s := range list {
			if s == n {
				return true
			}
		}
		return false
	}
	var out []Task
	for _, t := range tasks {
		if in(skip, t.Name) {
			continue
		}
		var pick bool
		switch {
		case len(only) > 0:
			pick = in(only, t.Name) || in(with, t.Name)
		default:
			pick = all || t.enabled() || in(with, t.Name)
		}
		if pick {
			out = append(out, t)
		}
	}
	return out, nil
}

// taskEnv is the environment for a task's commands: ours plus the task's env.
func taskEnv(t Task) []string {
	env := os.Environ()
	for _, k := range sortedKeys(t.Env) {
		env = append(env, k+"="+expandWith(t.Env[k], t.Env))
	}
	return env
}

// installed reports whether the task's `requires` is present, and what was checked.
func (t Task) installed() (string, bool) {
	req := t.Requires
	if req == "" {
		req = firstWord(t.Commands[0])
	}
	return req, req == "" || available(expandWith(req, t.Env))
}

func runTask(t Task, shell string, dryRun bool, interrupted *atomic.Bool) result {
	start := time.Now()
	fmt.Printf("\n%s==> %s%s\n", bold, t.Name, reset)

	env := taskEnv(t)

	if req, ok := t.installed(); !ok {
		if strings.ContainsRune(req, '/') {
			fmt.Printf("%sskipped: %s does not exist%s\n", yellow, req, reset)
		} else {
			fmt.Printf("%sskipped: %s not found on PATH%s\n", yellow, req, reset)
			fmt.Printf("%s  If %s is a shell function or alias (set up by your .zshrc or .bashrc),\n"+
				"  updatr can't see it: commands run in a fresh shell that skips those files.\n"+
				"  Run the script it wraps instead, or source the file that defines it first,\n"+
				"  and set requires = \"<path to that file>\". If %s is a real program,\n"+
				"  make sure its folder is on PATH.%s\n", dim, req, req, reset)
		}
		return result{"SKIP", t.Name, req + " not found", 0}
	}

	dir := ""
	if t.Dir != "" {
		dir = expandHome(expandWith(t.Dir, t.Env))
	}

	for _, c := range t.Commands {
		fmt.Printf("%s$ %s%s\n", dim, c, reset)
		if dryRun {
			continue
		}
		cmd := exec.Command(shell, "-c", c)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		cmd.Env = env
		cmd.Dir = dir
		err := cmd.Run()
		if interrupted.Load() {
			return result{"FAIL", t.Name, "interrupted", time.Since(start)}
		}
		if err != nil {
			detail := err.Error()
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				detail = fmt.Sprintf("exit %d", ee.ExitCode())
			}
			if len(t.Commands) > 1 {
				detail += ": " + c
			}
			return result{"FAIL", t.Name, detail, time.Since(start)}
		}
	}
	if dryRun {
		return result{"DRY", t.Name, "", 0}
	}
	return result{"OK", t.Name, "", time.Since(start)}
}

func printList(cfg *Config) {
	for _, t := range cfg.Tasks {
		state := ""
		if !t.enabled() {
			state = dim + " (disabled)" + reset
		}
		fmt.Printf("%s%s%s%s\n", bold, t.Name, reset, state)
		for _, c := range t.Commands {
			fmt.Printf("    %s\n", c)
		}
	}
}

func printSummary(results []result) {
	fmt.Printf("\n%sSummary%s\n", bold, reset)
	for _, r := range results {
		color := map[string]string{"OK": green, "FAIL": red, "SKIP": yellow, "DRY": dim}[r.status]
		line := fmt.Sprintf("%s%-4s%s  %s", color, r.status, reset, r.name)
		if r.detail != "" {
			line += " (" + r.detail + ")"
		}
		if r.dur >= 100*time.Millisecond {
			line += fmt.Sprintf(" %s%s%s", dim, r.dur.Round(100*time.Millisecond), reset)
		}
		fmt.Println(line)
	}
}

// available reports whether s is an executable on PATH or an existing path.
func available(s string) bool {
	if strings.ContainsRune(s, '/') {
		_, err := os.Stat(expandHome(s))
		return err == nil
	}
	_, err := exec.LookPath(s)
	return err == nil
}

// firstWord guesses which program a command runs, for the default
// `requires` check. It looks past sudo/env-style wrappers and returns ""
// when it can't tell (shell builtins, variable assignments, expansions).
func firstWord(cmd string) string {
	wrappers := map[string]bool{"sudo": true, "env": true, "nice": true, "nohup": true, "time": true, "command": true, "exec": true}
	builtins := map[string]bool{"source": true, ".": true, "cd": true, "export": true, "eval": true, "builtin": true, "if": true, "for": true, "while": true, "[": true, "[[": true, "{": true, "(": true}
	for _, f := range strings.Fields(cmd) {
		w := strings.Trim(f, `"'`)
		switch {
		case wrappers[w], strings.HasPrefix(w, "-"):
			continue
		case builtins[w], strings.ContainsAny(w, "=$`("):
			return ""
		default:
			return w
		}
	}
	return ""
}

// expand expands $VAR, ${VAR} and ${VAR:-default} from the environment.
func expand(s string) string { return expandWith(s, nil) }

func expandWith(s string, extra map[string]string) string {
	var mapping func(string) string
	mapping = func(key string) string {
		name, def, hasDef := strings.Cut(key, ":-")
		v, ok := extra[name]
		if !ok {
			v = os.Getenv(name)
		}
		if v == "" && hasDef {
			return os.Expand(def, mapping)
		}
		return v
	}
	return os.Expand(s, mapping)
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[1:])
		}
	}
	return p
}

func sortedKeys(m map[string]string) []string {
	return slices.Sorted(maps.Keys(m))
}
