# updatr

Runs the update commands you list in `~/.updatr.toml`, one task after another, then prints a summary.

## Install

On macOS or Linux (arm64 or x86_64):

    curl -fsSL https://raw.githubusercontent.com/refactorsoftware/updatr/main/install.sh | sh

This downloads the latest release for your machine, checks it against the
release's `checksums.txt`, and installs it to `~/.local/bin/updatr`. Run the same
command again to upgrade. To change the defaults:

    curl -fsSL https://raw.githubusercontent.com/refactorsoftware/updatr/main/install.sh | UPDATR_VERSION=v0.1.4 UPDATR_INSTALL_DIR="$HOME/bin" sh

You can read [`install.sh`](install.sh) before running it.

**Downloading by hand?** Builds are on the [releases page](https://github.com/refactorsoftware/updatr/releases).
On macOS, a binary downloaded in a web browser is blocked by Gatekeeper because
it isn't notarized. Clear the block with
`xattr -d com.apple.quarantine path/to/updatr`, or use the install command
above, which doesn't trigger it.

**From source** (needs Go):

    make install        # builds and copies to ~/.local/bin/updatr

On first run, updatr creates `~/.updatr.toml` with no tasks, just comments and a commented-out example (or run `updatr --init`). Add your tasks there.

## Usage

    updatr                       # run every enabled task
    updatr brew claude           # run only these tasks
    updatr --with brew-cleanup   # enabled tasks plus a disabled one
    updatr --skip gcloud         # everything except gcloud
    updatr --all                 # include disabled tasks
    updatr --list                # show tasks and their commands
    updatr --dry-run             # print commands without running them
    updatr --config path.toml    # use another config (or set UPDATR_CONFIG)

Exit status is 1 if any task failed, 2 for config/usage errors, 130 if interrupted.

## Config

```toml
shell = "/bin/zsh"            # default: $SHELL, then /bin/sh

[env]                         # set for every task; ${VAR:-default} supported
NONINTERACTIVE = "1"

[[task]]
name = "brew"
commands = ["brew update", "brew upgrade --yes"]

[[task]]
name = "brew-cleanup"
enabled = false               # only runs when named, --with, or --all
requires = "brew"             # skip if missing; default: the program the first command runs
commands = ["brew cleanup"]

[[task]]
name = "notes"
dir = "~/notes"               # working directory for the commands
env = { GIT_TERMINAL_PROMPT = "0" }   # extra variables for this task only
commands = ["git pull --ff-only"]
```

Commands within a task stop at the first failure; later tasks still run.
See `default_config.toml` for the starter file, which documents every key.

## Setting up different kinds of tools

Each command runs as `$shell -c "<command>"`: a fresh, non-interactive shell
that does **not** read `.zshrc` or `.bashrc`. That decides how to set up a tool.
To find out what kind of tool something is, run `type <name>` in your terminal.

| `type` says | What it is | How to set it up |
|---|---|---|
| `brew is /opt/homebrew/bin/brew` | A program on your PATH | List its commands. Nothing else needed. |
| `omz is a shell function` | Defined by your shell startup files | Call the script it wraps, or source the file that defines it first (see below). |
| `ll is an alias for ls -l` | An alias | Write out what the alias stands for. |
| `foo not found` | Not on PATH in this shell | Use its full path, or add its folder to `PATH` in `[env]`. |

### Programs on your PATH

Most tools: Homebrew, `gcloud`, `claude`, `npm`, `pipx`, `rustup`, `mas`.
updatr checks the program exists and skips the task if it doesn't.

```toml
[[task]]
name = "npm"
commands = ["npm update -g"]

[[task]]
name = "rust"
commands = ["rustup update"]
```

Use the tool's "don't ask" flag (`--yes`, `--quiet`, `-y`) or variable
(`NONINTERACTIVE=1`) so a prompt doesn't hold up the run. Prompts still work if
you're watching: updatr passes your keyboard through to each command.

### Tools that are really scripts (oh-my-zsh)

`omz update` is a shell function that calls oh-my-zsh's upgrade script, so call
the script directly. Set `requires` to the script so the check looks for the
file instead of a program called `omz`:

```toml
[[task]]
name = "oh-my-zsh"
requires = "~/.oh-my-zsh/tools/upgrade.sh"
commands = ['ZSH="$HOME/.oh-my-zsh" zsh -f "$HOME/.oh-my-zsh/tools/upgrade.sh"']
```

(Don't use `omz update` even through `zsh -i -c`: when it finds updates it
restarts your shell, which can leave the run stuck.)

### Shell functions with no script to call (nvm)

Load the file that defines the function, then call it, in the same command:

```toml
[[task]]
name = "node"
requires = "~/.nvm/nvm.sh"
commands = ['source "$HOME/.nvm/nvm.sh" && nvm install --lts --reinstall-packages-from=current']
```

Each command gets its own shell, so a `source` in one command doesn't carry
over to the next. Chain them with `&&` in one command.

### Programs that aren't on PATH

If a tool lives in a folder your `.zshrc` adds to `PATH`, updatr won't see that
folder. Use the full path, or add it in `[env]`:

```toml
[env]
PATH = "$HOME/.cargo/bin:$PATH"
```

### Commands that need your admin password

A command that runs `sudo` stops to ask for your password, and if you've walked
away, sudo gives up after a few minutes and the command fails. `sudo_if` avoids
that: before any task starts, updatr runs each selected task's `sudo_if`
command. If one exits 0, updatr asks for your password once, right then, and
keeps it fresh until the run finishes, so the task's own `sudo` doesn't stop to
ask. If every check exits 1, you're not asked at all.

updatr checks the password with sudo (you get three tries), then for the rest
of the run sets `SUDO_ASKPASS` to a small helper that hands the password to
sudo whenever sudo asks. This matters for Homebrew: its own `sudo` calls don't
reuse the password sudo has cached for your terminal, but Homebrew does use
`SUDO_ASKPASS` when it's set. sudo still uses its cache first and only runs
the helper when it really needs a password.

The password stays in updatr's memory for the run only. The helper fetches it
over a Unix socket in a private temporary folder that only your user can open;
it's never put in an environment variable, a command line or a file. When the
run ends, updatr wipes it from memory and deletes the folder. If your sudo
doesn't need a password at all, updatr doesn't ask for one.

**Homebrew.** Most upgrades need no password, but apps that install with a
macOS installer package (for example `session-manager-plugin`) do. The
built-in check `updatr --brew-needs-sudo` runs `brew update`, then exits 0 only
if an outdated cask will need your password, and prints which:

```toml
[[task]]
name = "homebrew"
sudo_if = "updatr --brew-needs-sudo"
commands = ["brew update", "brew upgrade --yes"]
```

**Commands that always need it.** Use `sudo_if = "true"`:

```toml
[[task]]
name = "macos"
enabled = false
sudo_if = "true"
commands = ["sudo softwareupdate --install --all"]
```

**Your own check.** Any command works: exit 0 for "will need the password",
1 for "won't". Any other result is treated as a failed check: updatr warns and
doesn't ask, and the task runs anyway (it may stop to ask later).

Notes:
- Checks only run for tasks selected in this run whose program is installed.
  `--dry-run` shows the checks without running them.
- If you press Ctrl-C at the prompt, the run stops. If you give no password,
  get it wrong three times, or there's no terminal (a scheduled run, say),
  updatr warns and carries on; those tasks may fail when they reach `sudo`.
- To make the prompt a fingerprint tap, macOS can use Touch ID for sudo: see
  `/etc/pam.d/sudo_local.template` on your Mac.
- The automatic `requires` check looks past `sudo`, so the `macos` task above
  is skipped if `softwareupdate` is missing.

### Updating something in a folder

```toml
[[task]]
name = "notes"
dir = "~/notes"
commands = ["git pull --ff-only"]
```

### Checking your setup

    updatr --list       # what's configured
    updatr --dry-run    # what would run, and which tasks would be skipped

A dry run still does the `requires` checks, so it shows a skipped task and
explains why before you run anything for real.

## License

MIT. See [LICENSE](LICENSE).
