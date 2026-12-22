# updatr

Runs the update commands you list in `~/.updatr.toml`, one task after another, then prints a summary.

## Install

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
requires = "brew"             # skip if missing; default: first word of first command
commands = ["brew cleanup"]

[[task]]
name = "dotfiles"
dir = "~/dotfiles"
env = { GIT_TERMINAL_PROMPT = "0" }
commands = ["git pull --ff-only"]
```

Commands within a task stop at the first failure; later tasks still run.
See `default_config.toml` for the starter file, which documents every key.
