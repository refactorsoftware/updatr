package main

import (
	"encoding/json"
	"testing"
)

func TestCaskNeedsSudo(t *testing.T) {
	cases := map[string]struct {
		artifacts string
		want      bool
	}{
		// From `brew info --cask --json=v2 session-manager-plugin`.
		"pkg": {`[
 {"uninstall": [{"pkgutil": "session-manager-plugin"}]},
 {"pkg": ["session-manager-plugin.pkg"]},
 {"binary": ["/usr/local/sessionmanagerplugin/bin/session-manager-plugin"], "target": "/opt/homebrew/bin/session-manager-plugin"}
]`, true},
		"uninstall pkgutil only":        {`[{"uninstall": [{"pkgutil": "com.example.pkg"}]}, {"app": ["Example.app"]}]`, true},
		"installer script with sudo":    {`[{"installer": [{"script": {"executable": "install.sh", "sudo": true}}]}]`, true},
		"installer script without sudo": {`[{"installer": [{"script": {"executable": "install.sh", "sudo": false}}]}]`, false},
		// From maccy and wezterm: plain apps and binaries.
		"app with quit": {`[{"uninstall": [{"quit": "org.p0deje.Maccy"}]}, {"app": ["Maccy.app"]}, {"zap": [{"trash": "~/Library/x"}]}]`, false},
		"binaries":      {`[{"app": ["WezTerm.app"]}, {"binary": ["wezterm"]}]`, false},
		// zap only runs on `brew uninstall --zap`, never on upgrade.
		"zap pkgutil": {`[{"app": ["X.app"]}, {"zap": [{"pkgutil": "com.example"}]}]`, false},
	}
	for name, c := range cases {
		var a []map[string]json.RawMessage
		if err := json.Unmarshal([]byte(c.artifacts), &a); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := caskNeedsSudo(a); got != c.want {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}
}

func TestFirstWord(t *testing.T) {
	for cmd, want := range map[string]string{
		"brew update":                       "brew",
		"sudo softwareupdate -i -a":         "softwareupdate",
		"sudo -n tool":                      "tool",
		`source "$HOME/.nvm/nvm.sh" && nvm`: "",
		`ZSH=x zsh -f upgrade.sh`:           "",
		`"$HOME/bin/tool" --x`:              "",
	} {
		if got := firstWord(cmd); got != want {
			t.Errorf("firstWord(%q) = %q, want %q", cmd, got, want)
		}
	}
}
