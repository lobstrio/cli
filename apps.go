package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// lobstr.io's MCP server, hosted: an app signs its person in by OAuth the first time a tool needs their account.
// Some apps only sign in when they connect: `?login=1` asks for the sign-in at once.
const (
	mcpName     = "lobstr-io"
	mcpURL      = "https://api.lobstr.io/v2/mcp"
	mcpLoginURL = mcpURL + "?login=1"
	mcpMark     = "api.lobstr.io/v2/mcp" // what says the server is already in an app's settings
)

// aiApp is an AI app `lobstr connect` knows: how to tell it is on this machine, whether lobstr.io's server is
// already in it, and how to add it. An app with its own command for it is asked through that command (the app
// owns its settings' format); the others have one key set in their settings file, the rest left as it was.
type aiApp struct {
	ID      string
	Title   string
	Aliases []string
	found   func(app *App) bool
	has     func(app *App) bool
	// add adds the server and returns what is left for the person to do, if anything. `plan` only says what it
	// would run or write.
	add  func(app *App) (next string, err error)
	plan func(app *App) string
}

func aiApps() []aiApp {
	return []aiApp{
		{
			ID: "claude-code", Title: "Claude Code", Aliases: []string{"claude", "claudecode"},
			found: func(app *App) bool { return app.onPath("claude") },
			has: func(app *App) bool {
				return jsonHasServer(filepath.Join(app.Home, ".claude.json"), []string{"mcpServers"})
			},
			add: func(app *App) (string, error) {
				return "", app.runApp("claude", "mcp", "add", "--transport", "http", "--scope", "user", mcpName, mcpURL)
			},
			plan: func(*App) string {
				return "claude mcp add --transport http --scope user " + mcpName + " " + mcpURL
			},
		},
		{
			ID: "codex", Title: "Codex",
			found: func(app *App) bool { return app.onPath("codex") },
			has:   func(app *App) bool { return fileHas(filepath.Join(app.Home, ".codex", "config.toml"), mcpMark) },
			add: func(app *App) (string, error) {
				return "", app.runApp("codex", "mcp", "add", mcpName, "--url", mcpURL)
			},
			plan: func(*App) string { return "codex mcp add " + mcpName + " --url " + mcpURL },
		},
		{
			ID: "cursor", Title: "Cursor",
			found: func(app *App) bool {
				return app.onPath("cursor") || exists(filepath.Join(app.Home, ".cursor", "mcp.json")) || app.hasMacApp("Cursor")
			},
			has: func(app *App) bool {
				return jsonHasServer(filepath.Join(app.Home, ".cursor", "mcp.json"), []string{"mcpServers"})
			},
			add: func(app *App) (string, error) {
				return "", app.setServer(filepath.Join(app.Home, ".cursor", "mcp.json"), []string{"mcpServers", mcpName}, map[string]any{"url": mcpURL})
			},
			plan: func(app *App) string {
				return `set mcpServers.` + mcpName + ` = {"url": "` + mcpURL + `"} in ` + filepath.Join(app.Home, ".cursor", "mcp.json")
			},
		},
		{
			ID: "vscode", Title: "VS Code", Aliases: []string{"code", "vs-code", "visual-studio-code"},
			found: func(app *App) bool { return app.onPath("code") },
			has:   func(app *App) bool { return jsonHasServer(app.vscodeSettings(), []string{"servers"}) },
			add: func(app *App) (string, error) {
				return "", app.runApp("code", "--add-mcp", vscodeServer())
			},
			plan: func(*App) string { return "code --add-mcp '" + vscodeServer() + "'" },
		},
		{
			ID: "grok", Title: "Grok",
			found: func(app *App) bool { return app.onPath("grok") },
			has: func(app *App) bool {
				plugins, _ := filepath.Glob(filepath.Join(app.Home, ".grok", "installed-plugins", "*lobstr*"))
				return len(plugins) > 0 || fileHas(filepath.Join(app.Home, ".grok", "config.toml"), mcpMark)
			},
			add: func(app *App) (string, error) {
				return "in Grok: /mcps, pick lobstr-io, press i to sign in", app.runApp("grok", "plugin", "install", "lobstrio/lobstr-mcp#grok-plugin", "--trust")
			},
			plan: func(*App) string { return "grok plugin install lobstrio/lobstr-mcp#grok-plugin --trust" },
		},
		{
			ID: "hermes", Title: "Hermes",
			found: func(app *App) bool { return app.onPath("hermes") },
			has:   func(app *App) bool { return fileHas(filepath.Join(app.Home, ".hermes", "config.yaml"), mcpMark) },
			add: func(app *App) (string, error) {
				return "", app.runApp("hermes", "mcp", "add", mcpName, "--url", mcpLoginURL, "--auth", "oauth")
			},
			plan: func(*App) string {
				return `hermes mcp add ` + mcpName + ` --url "` + mcpLoginURL + `" --auth oauth`
			},
		},
		{
			ID: "devin", Title: "Devin",
			found: func(app *App) bool { return app.onPath("devin") },
			has: func(app *App) bool {
				return fileHas(filepath.Join(app.configHome(), "devin", "mcp_config.json"), mcpMark)
			},
			add: func(app *App) (string, error) {
				return "then, in a plain terminal: devin mcp login " + mcpName, app.runApp("devin", "mcp", "add", "--scope", "user", "--transport", "http", mcpName, mcpLoginURL)
			},
			plan: func(*App) string {
				return `devin mcp add --scope user --transport http ` + mcpName + ` "` + mcpLoginURL + `"`
			},
		},
	}
}

func vscodeServer() string {
	raw, _ := json.Marshal(map[string]string{"name": mcpName, "type": "http", "url": mcpURL})
	return string(raw)
}

func (app *App) vscodeSettings() string {
	switch app.OS {
	case "darwin":
		return filepath.Join(app.Home, "Library", "Application Support", "Code", "User", "mcp.json")
	case "windows":
		return filepath.Join(app.Env("APPDATA"), "Code", "User", "mcp.json")
	}
	return filepath.Join(app.configHome(), "Code", "User", "mcp.json")
}

func (app *App) configHome() string {
	if dir := app.Env("XDG_CONFIG_HOME"); dir != "" {
		return dir
	}
	return filepath.Join(app.Home, ".config")
}

func (app *App) onPath(name string) bool {
	_, err := app.LookPath(name)
	return err == nil
}

func (app *App) hasMacApp(name string) bool {
	if app.OS != "darwin" {
		return false
	}
	system := app.Env("LOBSTR_APPS_DIR") // tests look in a folder of their own
	if system == "" {
		system = "/Applications"
	}
	return exists(filepath.Join(system, name+".app")) || exists(filepath.Join(app.Home, "Applications", name+".app"))
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func fileHas(path, mark string) bool {
	raw, err := os.ReadFile(path)
	return err == nil && strings.Contains(string(raw), mark)
}

// jsonHasServer says whether a JSON settings file lists, under `path`, a server at lobstr.io's address.
func jsonHasServer(file string, path []string) bool {
	servers := readJSONPath(file, path)
	if servers == nil || servers.kind != 'o' {
		return false
	}
	for _, server := range servers.vals {
		for _, key := range []string{"url", "serverUrl", "httpUrl"} {
			if strings.Contains(server.get(key).text(), mcpMark) {
				return true
			}
		}
	}
	return false
}

// setServer sets one key of an app's JSON settings; a file with comments is left alone and the person is told
// what to add.
func (app *App) setServer(file string, path []string, server map[string]any) error {
	_, err := editJSONFile(file, path, server)
	if errors.Is(err, errNotPlainJSON) {
		raw, _ := json.Marshal(server)
		return fail("settings_not_plain_json", file+" holds comments or is not plain JSON: it was left as it is.",
			`Add this under "`+strings.Join(path[:len(path)-1], ".")+`": "`+path[len(path)-1]+`": `+string(raw))
	}
	return err
}

// runApp runs an app's own command. What it says is shown as it comes (some open a sign-in and wait for it); with
// --json it is kept for the error only.
func (app *App) runApp(name string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	out, err := app.RunApp(ctx, name, args...)
	if err != nil {
		said := lastLine(out)
		if said == "" {
			said = err.Error()
		}
		return fmt.Errorf("%s said: %s", name, said)
	}
	return nil
}

func lastLine(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// connectApps adds the MCP server to the AI apps found on this machine, or to the ones named.
func connectApps(app *App, args parsed) error {
	known := aiApps()
	var chosen []aiApp
	if len(args.pos) == 0 {
		for _, a := range known {
			if a.found(app) {
				chosen = append(chosen, a)
			}
		}
	} else {
		for _, typed := range args.pos {
			a, ok := findApp(known, typed)
			if !ok {
				return usagef("No AI app named %q here. lobstr connect knows: %s. Any other app: add the URL %s to it.", typed, appNames(known), mcpURL)
			}
			chosen = append(chosen, a)
		}
	}
	type result struct {
		App    string `json:"app"`
		Status string `json:"status"` // added, already, missing, failed, planned
		Note   string `json:"note,omitempty"`
		title  string
	}
	var results []result
	failed := 0
	for _, a := range chosen {
		r := result{App: a.ID, title: a.Title}
		switch {
		case !a.found(app):
			r.Status, r.Note = "missing", a.Title+" was not found on this machine"
			failed++
		case a.has(app):
			r.Status = "already"
		case args.has("dry-run"):
			r.Status, r.Note = "planned", a.plan(app)
		default:
			next, err := a.add(app)
			var said *cliError
			switch {
			case errors.As(err, &said):
				r.Status, r.Note = "failed", said.msg+" "+said.hint
				failed++
			case err != nil:
				r.Status, r.Note = "failed", err.Error()
				failed++
			default:
				r.Status, r.Note = "added", next
			}
		}
		results = append(results, r)
	}
	if !app.human() {
		if results == nil {
			results = []result{}
		}
		app.printValue(results)
	} else {
		width := 0
		for _, r := range results {
			width = max(width, len(r.title))
		}
		for _, r := range results {
			mark, text := app.ok(), ""
			switch r.Status {
			case "added":
				text = "added"
				if r.Note != "" {
					text += app.dim(" · " + r.Note)
				}
			case "already":
				text = app.dim("already there")
			case "planned":
				mark, text = app.dim("·"), r.Note
			default:
				mark, text = app.paint("31", "✗"), r.Note
			}
			fmt.Fprintf(app.Out, "%s %-*s  %s\n", mark, width, r.title, text)
		}
		if len(results) == 0 {
			fmt.Fprintf(app.Out, "No AI app lobstr connect knows was found on this machine (%s).\n", appNames(known))
			fmt.Fprintf(app.Out, "In any app that takes an MCP server, add this URL and sign in when it asks: %s\n", mcpURL)
		} else if !args.has("dry-run") {
			app.note("%s", app.dim("Each app signs you in to lobstr.io the first time a tool needs your account. Others: add "+mcpURL))
		}
	}
	if failed > 0 {
		return errQuiet
	}
	return nil
}

func findApp(known []aiApp, typed string) (aiApp, bool) {
	name := strings.ToLower(strings.TrimSpace(typed))
	for _, a := range known {
		if name == a.ID || name == strings.ToLower(a.Title) {
			return a, true
		}
		for _, alias := range a.Aliases {
			if name == alias {
				return a, true
			}
		}
	}
	return aiApp{}, false
}

func appNames(known []aiApp) string {
	names := make([]string, 0, len(known))
	for _, a := range known {
		names = append(names, a.ID)
	}
	return strings.Join(names, ", ")
}
