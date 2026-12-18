package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// install puts programs on the test machine's PATH and records what `lobstr connect` runs.
func (m *machine) install(programs ...string) *[]string {
	var ran []string
	m.app.LookPath = func(name string) (string, error) {
		for _, p := range programs {
			if p == name {
				return "/usr/local/bin/" + name, nil
			}
		}
		return "", fmt.Errorf("no %s here", name)
	}
	m.app.RunApp = func(_ context.Context, name string, args ...string) ([]byte, error) {
		ran = append(ran, name+" "+strings.Join(args, " "))
		if name == "devin" {
			return []byte("warming up\nerror: not signed in to Devin\n"), fmt.Errorf("exit status 1")
		}
		return nil, nil
	}
	return &ran
}

func TestConnectAddsToTheAppsFound(t *testing.T) {
	m := newMachine(t)
	ran := m.install("claude", "codex", "devin")
	// Codex already has it; Cursor is there by its settings file, with another server in it.
	must(t, os.MkdirAll(filepath.Join(m.app.Home, ".codex"), 0o700))
	must(t, os.WriteFile(filepath.Join(m.app.Home, ".codex", "config.toml"), []byte("[mcp_servers.lobstr-io]\nurl = \"https://api.lobstr.io/v2/mcp\"\n"), 0o600))
	must(t, os.MkdirAll(filepath.Join(m.app.Home, ".cursor"), 0o700))
	cursor := filepath.Join(m.app.Home, ".cursor", "mcp.json")
	must(t, os.WriteFile(cursor, []byte("{\n  \"mcpServers\": {\n    \"other\": {\n      \"url\": \"https://example.com/mcp\"\n    }\n  }\n}\n"), 0o600))
	// A project of Claude Code's that has the server does not make it the person's own.
	must(t, os.WriteFile(filepath.Join(m.app.Home, ".claude.json"), []byte(`{"projects":{"/p":{"mcpServers":{"lobstr-v2":{"type":"http","url":"https://api.lobstr.io/v2/mcp"}}}}}`), 0o600))

	code := m.run("connect")
	var results []map[string]string
	must(t, json.Unmarshal(m.out.Bytes(), &results))
	got := map[string]string{}
	for _, r := range results {
		got[r["app"]] = r["status"]
	}
	want := map[string]string{"claude-code": "added", "codex": "already", "cursor": "added", "devin": "failed"}
	if fmt.Sprint(got) != fmt.Sprint(want) || code != 1 {
		t.Errorf("exit %d: got %v, want %v", code, got, want)
	}
	if len(*ran) != 2 || (*ran)[0] != "claude mcp add --transport http --scope user lobstr-io https://api.lobstr.io/v2/mcp" ||
		(*ran)[1] != "devin mcp add --scope user --transport http lobstr-io https://api.lobstr.io/v2/mcp?login=1" {
		t.Errorf("ran: %q", *ran)
	}
	if !strings.Contains(m.out.String(), "not signed in to Devin") {
		t.Errorf("an app's refusal is said in its own words: %s", m.out)
	}
	raw, _ := os.ReadFile(cursor)
	if want := "{\n  \"mcpServers\": {\n    \"other\": {\n      \"url\": \"https://example.com/mcp\"\n    },\n    \"lobstr-io\": {\n      \"url\": \"https://api.lobstr.io/v2/mcp\"\n    }\n  }\n}\n"; string(raw) != want {
		t.Errorf("cursor's settings:\n%s", raw)
	}
	// Again: nothing is run or written twice.
	*ran = nil
	m.run("connect", "cursor", "codex")
	if len(*ran) != 0 || strings.Count(m.out.String(), `"already"`) != 2 {
		t.Errorf("ran %q: %s", *ran, m.out)
	}
}

func TestConnectDryRunAndNames(t *testing.T) {
	m := newMachine(t)
	ran := m.install("claude", "code")
	m.app.OutTTY = true
	if code := m.run("connect", "--dry-run"); code != 0 || len(*ran) != 0 {
		t.Errorf("exit %d, ran %q", code, *ran)
	}
	for _, line := range []string{"· Claude Code  claude mcp add --transport http --scope user lobstr-io https://api.lobstr.io/v2/mcp",
		`· VS Code      code --add-mcp '{"name":"lobstr-io","type":"http","url":"https://api.lobstr.io/v2/mcp"}'`} {
		if !strings.Contains(m.out.String(), line) {
			t.Errorf("missing %q in:\n%s", line, m.out)
		}
	}
	if code := m.run("connect", "zed"); code != 2 || !strings.Contains(m.err.String(), "https://api.lobstr.io/v2/mcp") {
		t.Errorf("exit %d: %s", code, m.err)
	}
	if code := m.run("connect", "claude"); code != 0 || len(*ran) != 1 {
		t.Errorf("an app goes by its other names too: exit %d, ran %q", code, *ran)
	}
	// A site is not an AI app: the person means their account.
	if code := m.run("connect", "linkedin"); code != 1 || !strings.Contains(m.err.String(), "LinkedIn accounts") {
		t.Errorf("exit %d: %s", code, m.err)
	}
}

func TestConnectSaysWhenNoAppIsFound(t *testing.T) {
	m := newMachine(t)
	m.install()
	m.app.OutTTY = true
	if code := m.run("connect"); code != 0 || !strings.Contains(m.out.String(), "add this URL and sign in when it asks: https://api.lobstr.io/v2/mcp") {
		t.Errorf("exit %d: %s", code, m.out)
	}
}
