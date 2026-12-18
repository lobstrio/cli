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
		if name == "grok" {
			return []byte("cloning\nerror: could not reach github.com\n"), fmt.Errorf("exit status 1")
		}
		return nil, nil
	}
	return &ran
}

func statuses(t *testing.T, m *machine) map[string]string {
	t.Helper()
	var results []map[string]string
	must(t, json.Unmarshal(m.out.Bytes(), &results))
	got := map[string]string{}
	for _, r := range results {
		got[r["app"]] = r["status"]
	}
	return got
}

func TestConnectAddsToTheAppsFound(t *testing.T) {
	m := newMachine(t)
	ran := m.install("claude", "codex", "devin", "hermes", "grok", "code", "gemini")
	home := m.app.Home
	codex := filepath.Join(home, ".codex", "config.toml")
	must(t, os.MkdirAll(filepath.Dir(codex), 0o700))
	must(t, os.WriteFile(codex, []byte("# my settings\nmodel = \"o5\"\n\n[projects.\"/p\"]\ntrust_level = \"trusted\""), 0o600))
	// Cursor is there by its folder, with another server in its settings.
	cursor := filepath.Join(home, ".cursor", "mcp.json")
	must(t, os.MkdirAll(filepath.Dir(cursor), 0o700))
	must(t, os.WriteFile(cursor, []byte("{\n  \"mcpServers\": {\n    \"other\": {\n      \"url\": \"https://example.com/mcp\"\n    }\n  }\n}\n"), 0o600))
	// A project of Claude Code's that has the server does not make it the person's own.
	must(t, os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"projects":{"/p":{"mcpServers":{"lobstr-v2":{"type":"http","url":"https://api.lobstr.io/v2/mcp"}}}}}`), 0o600))

	code := m.run("connect")
	got := statuses(t, m)
	want := map[string]string{"claude-code": "added", "codex": "added", "cursor": "added", "vscode": "added", "gemini": "added",
		"grok": "failed", "hermes": "manual", "devin": "added"}
	if fmt.Sprint(got) != fmt.Sprint(want) || code != 1 {
		t.Errorf("exit %d:\n got %v\nwant %v", code, got, want)
	}
	wantRan := []string{
		"claude mcp add --scope user --transport http lobstr-io https://api.lobstr.io/v2/mcp",
		`code --add-mcp {"name":"lobstr-io","type":"http","url":"https://api.lobstr.io/v2/mcp"}`,
		"grok plugin install lobstrio/lobstr-mcp#grok-plugin --trust",
	}
	if fmt.Sprint(*ran) != fmt.Sprint(wantRan) {
		t.Errorf("ran:\n got %q\nwant %q", *ran, wantRan)
	}
	if !strings.Contains(m.out.String(), "could not reach github.com") || !strings.Contains(m.out.String(), "hermes mcp add lobstr-io --url") {
		t.Errorf("a refusal is said in the app's own words, a manual step with its line: %s", m.out)
	}
	raw, _ := os.ReadFile(codex)
	if want := "# my settings\nmodel = \"o5\"\n\n[projects.\"/p\"]\ntrust_level = \"trusted\"\n\n[mcp_servers.lobstr-io]\nurl = \"https://api.lobstr.io/v2/mcp\"\n"; string(raw) != want {
		t.Errorf("codex's settings:\n%s", raw)
	}
	raw, _ = os.ReadFile(cursor)
	if want := "{\n  \"mcpServers\": {\n    \"other\": {\n      \"url\": \"https://example.com/mcp\"\n    },\n    \"lobstr-io\": {\n      \"url\": \"https://api.lobstr.io/v2/mcp\"\n    }\n  }\n}\n"; string(raw) != want {
		t.Errorf("cursor's settings:\n%s", raw)
	}
	raw, _ = os.ReadFile(filepath.Join(home, ".config", "devin", "mcp_config.json"))
	if want := "{\n  \"mcpServers\": {\n    \"lobstr-io\": {\n      \"transport\": \"http\",\n      \"url\": \"https://api.lobstr.io/v2/mcp?login=1\"\n    }\n  }\n}\n"; string(raw) != want {
		t.Errorf("devin's settings:\n%s", raw)
	}
	raw, _ = os.ReadFile(filepath.Join(home, ".gemini", "settings.json"))
	if !strings.Contains(string(raw), `"enabled": true`) || !strings.Contains(string(raw), `"type": "http"`) {
		t.Errorf("gemini's settings:\n%s", raw)
	}
	// Again: what is there is neither run nor written twice.
	*ran = nil
	m.run("connect", "cursor", "codex", "devin", "gemini")
	if len(*ran) != 0 || strings.Count(m.out.String(), `"already"`) != 4 {
		t.Errorf("ran %q: %s", *ran, m.out)
	}
}

func TestConnectVSCodeByItsVersion(t *testing.T) {
	m := newMachine(t)
	ran := m.install("code")
	exec := m.app.Exec
	m.app.Exec = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == "code" {
			return []byte("1.143.2\nabcdef\narm64\n"), nil
		}
		return exec(ctx, name, args...)
	}
	if code := m.run("connect"); code != 0 || len(*ran) != 0 {
		t.Fatalf("exit %d, ran %q: %s", code, *ran, m.err)
	}
	raw, _ := os.ReadFile(filepath.Join(m.app.Home, ".copilot", "mcp-config.json"))
	var settings struct {
		Servers map[string]struct {
			Type  string   `json:"type"`
			URL   string   `json:"url"`
			Tools []string `json:"tools"`
		} `json:"mcpServers"`
	}
	must(t, json.Unmarshal(raw, &settings))
	if s := settings.Servers["lobstr-io"]; s.Type != "http" || s.URL != "https://api.lobstr.io/v2/mcp" || len(s.Tools) != 1 || s.Tools[0] != "*" {
		t.Errorf("copilot's settings:\n%s", raw)
	}
}

func TestConnectWithAPersonThere(t *testing.T) {
	m := newMachine(t)
	ran := m.install("hermes")
	must(t, os.MkdirAll(filepath.Join(m.env["LOBSTR_APPS_DIR"], "Claude.app"), 0o700))
	opened := ""
	m.app.OpenURL = func(u string) error { opened = u; return nil }
	m.app.InTTY, m.app.ErrTTY, m.app.OutTTY = true, true, true
	if code := m.run("connect"); code != 0 {
		t.Fatalf("exit %d: %s", code, m.err)
	}
	if len(*ran) != 1 || !strings.HasPrefix((*ran)[0], "hermes mcp add lobstr-io --url https://api.lobstr.io/v2/mcp?login=1 --auth oauth") {
		t.Errorf("ran %q", *ran)
	}
	if opened != "https://claude.ai/customize/connectors?modal=add-custom-connector&connectorName=lobstr.io&connectorUrl=https%3A%2F%2Fapi.lobstr.io%2Fv2%2Fmcp" {
		t.Errorf("opened %q", opened)
	}
	if !strings.Contains(m.out.String(), "✓ Hermes  added") || !strings.Contains(m.out.String(), "→ Claude  in the page that opened: Add, then Connect") {
		t.Errorf("said:\n%s", m.out)
	}
}

func TestConnectDryRunAndNames(t *testing.T) {
	m := newMachine(t)
	ran := m.install("claude", "code")
	m.app.OutTTY = true
	if code := m.run("connect", "--dry-run"); code != 0 || len(*ran) != 0 {
		t.Errorf("exit %d, ran %q", code, *ran)
	}
	for _, line := range []string{"· Claude Code  claude mcp add --scope user --transport http lobstr-io https://api.lobstr.io/v2/mcp",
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
	m.profile("Default", "Work", testCookie{host: ".x.com", name: "auth_token", value: "a"}, testCookie{host: ".x.com", name: "ct0", value: "c"})
	if code := m.run("connect", "x", "--dry-run"); code != 0 || !strings.Contains(m.out.String(), "Would connect X") {
		t.Errorf("exit %d: %s %s", code, m.out, m.err)
	}
}

func TestConnectLeavesOddSettingsAlone(t *testing.T) {
	m := newMachine(t)
	m.install("codex")
	codex := filepath.Join(m.app.Home, ".codex", "config.toml")
	must(t, os.MkdirAll(filepath.Dir(codex), 0o700))
	before := "mcp_servers = { other = { url = \"https://example.com\" } }\n"
	must(t, os.WriteFile(codex, []byte(before), 0o600))
	cursor := filepath.Join(m.app.Home, ".cursor", "mcp.json")
	must(t, os.MkdirAll(filepath.Dir(cursor), 0o700))
	commented := "{\n  // mine\n  \"mcpServers\": {}\n}\n"
	must(t, os.WriteFile(cursor, []byte(commented), 0o600))
	if code := m.run("connect"); code != 1 {
		t.Errorf("exit %d: %s", code, m.out)
	}
	for file, want := range map[string]string{codex: before, cursor: commented} {
		if raw, _ := os.ReadFile(file); string(raw) != want {
			t.Errorf("%s was touched:\n%s", file, raw)
		}
	}
	if !strings.Contains(m.out.String(), "left as it is") {
		t.Errorf("said: %s", m.out)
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
