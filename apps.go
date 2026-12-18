package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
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
// already in it, and how to add it.
//
// Each app is given the server the way its own documentation says, read on 18/12/2026:
//   - an app whose settings are its own live state is asked through its own command (Claude Code);
//   - an app whose command signs in at once and waits for the browser gets its settings written instead, and
//     the sign-in is left for when the person wants it (Codex, Devin);
//   - a settings file has one key set, the rest left as it was; a file with comments is left alone;
//   - an app that takes a remote server from its account only gets the page that adds it (Claude).
type aiApp struct {
	ID      string
	Title   string
	Aliases []string
	found   func(app *App) bool
	has     func(app *App) bool
	// add adds the server. `next` is what is left for the person to do, if anything; `manual` says the app could
	// not be given the server from here and `next` is then the whole way to do it.
	add func(app *App) (next string, manual bool, err error)
	// plan says what add would run or write.
	plan func(app *App) string
}

func aiApps() []aiApp {
	return []aiApp{
		{
			ID: "claude-code", Title: "Claude Code", Aliases: []string{"claude", "claudecode"},
			found: func(app *App) bool { return app.onPath("claude") },
			// The person's own servers are at the top of the file; a project's are not theirs everywhere.
			has: func(app *App) bool {
				return jsonHasServer(filepath.Join(app.Home, ".claude.json"), []string{"mcpServers"})
			},
			add: func(app *App) (string, bool, error) {
				return "sign in: claude mcp login " + mcpName, false,
					app.runApp("claude", "mcp", "add", "--scope", "user", "--transport", "http", mcpName, mcpURL)
			},
			plan: func(*App) string {
				return "claude mcp add --scope user --transport http " + mcpName + " " + mcpURL
			},
		},
		{
			ID: "codex", Title: "Codex",
			found: func(app *App) bool { return app.onPath("codex") },
			has:   func(app *App) bool { return fileHas(app.codexConfig(), mcpMark) },
			// `codex mcp add --url` signs in at once and waits for the browser: the table is written instead.
			add: func(app *App) (string, bool, error) {
				return "sign in: codex mcp login " + mcpName, false,
					appendTOMLTable(app.codexConfig(), "mcp_servers", mcpName, `url = "`+mcpURL+`"`)
			},
			plan: func(app *App) string {
				return `add [mcp_servers.` + mcpName + `] url = "` + mcpURL + `" to ` + app.codexConfig()
			},
		},
		{
			ID: "cursor", Title: "Cursor",
			found: func(app *App) bool {
				return app.onPath("cursor") || exists(filepath.Join(app.Home, ".cursor")) || app.hasMacApp("Cursor")
			},
			has: func(app *App) bool {
				return jsonHasServer(filepath.Join(app.Home, ".cursor", "mcp.json"), []string{"mcpServers"})
			},
			add: func(app *App) (string, bool, error) {
				return "restart Cursor, then Connect on " + mcpName + " in its MCP settings", false,
					app.setServer(filepath.Join(app.Home, ".cursor", "mcp.json"), []string{"mcpServers", mcpName}, map[string]any{"url": mcpURL})
			},
			plan: func(app *App) string {
				return `set mcpServers.` + mcpName + ` = {"url": "` + mcpURL + `"} in ` + filepath.Join(app.Home, ".cursor", "mcp.json")
			},
		},
		{
			ID: "vscode", Title: "VS Code", Aliases: []string{"code", "vs-code", "visual-studio-code", "copilot"},
			found: func(app *App) bool { return app.onPath("code") },
			has: func(app *App) bool {
				return jsonHasServer(app.vscodeProfile(), []string{"servers"}) || jsonHasServer(app.copilotConfig(), []string{"mcpServers"})
			},
			// Two homes for a server: the editor's own profile, which `code --add-mcp` writes, and since VS Code 1.143
			// Copilot's file, shared with the Copilot CLI. The one this VS Code reads by default is written.
			add: func(app *App) (string, bool, error) {
				if app.vscodeNative() {
					return "", false, app.setServer(app.copilotConfig(), []string{"mcpServers", mcpName}, copilotServer())
				}
				return "", false, app.runApp("code", "--add-mcp", vscodeServer())
			},
			plan: func(app *App) string {
				if app.vscodeNative() {
					raw, _ := json.Marshal(copilotServer())
					return "set mcpServers." + mcpName + " = " + string(raw) + " in " + app.copilotConfig()
				}
				return "code --add-mcp '" + vscodeServer() + "'"
			},
		},
		{
			ID: "gemini", Title: "Gemini CLI", Aliases: []string{"gemini-cli"},
			found: func(app *App) bool { return app.onPath("gemini") },
			has:   func(app *App) bool { return fileHas(app.geminiSettings(), mcpMark) },
			// The sign-in starts by itself only when the entry says `oauth.enabled`, which `gemini mcp add` cannot
			// write: the key is set in the settings. A settings file with comments goes through Gemini's own
			// command, which keeps them, and the person signs in from a session.
			add: func(app *App) (string, bool, error) {
				_, err := editJSONFile(app.geminiSettings(), []string{"mcpServers", mcpName}, geminiServer())
				if errors.Is(err, errNotPlainJSON) {
					return "sign in, in Gemini: /mcp auth " + mcpName, false,
						app.runApp("gemini", "mcp", "add", "--scope", "user", "--transport", "http", mcpName, mcpURL)
				}
				return "", false, err
			},
			plan: func(app *App) string {
				raw, _ := json.Marshal(geminiServer())
				return "set mcpServers." + mcpName + " = " + string(raw) + " in " + app.geminiSettings()
			},
		},
		{
			ID: "grok", Title: "Grok",
			found: func(app *App) bool { return app.onPath("grok") },
			has: func(app *App) bool {
				plugins, _ := filepath.Glob(filepath.Join(app.Home, ".grok", "installed-plugins", "*lobstr*"))
				return len(plugins) > 0 || fileHas(filepath.Join(app.Home, ".grok", "config.toml"), mcpMark)
			},
			add: func(app *App) (string, bool, error) {
				return "sign in, in Grok: /mcps, pick " + mcpName + ", press i", false,
					app.runApp("grok", "plugin", "install", "lobstrio/lobstr-mcp#grok-plugin", "--trust")
			},
			plan: func(*App) string { return "grok plugin install lobstrio/lobstr-mcp#grok-plugin --trust" },
		},
		{
			ID: "hermes", Title: "Hermes",
			found: func(app *App) bool { return app.onPath("hermes") },
			has:   func(app *App) bool { return fileHas(filepath.Join(app.Home, ".hermes", "config.yaml"), mcpMark) },
			// Hermes' own command asks two questions and signs in: it runs when a person is there to answer, and is
			// handed over otherwise (it saves nothing without its answers).
			add: func(app *App) (string, bool, error) {
				line := `hermes mcp add ` + mcpName + ` --url "` + mcpLoginURL + `" --auth oauth`
				if !app.attended() {
					return "run it in a terminal, it asks two questions: " + line, true, nil
				}
				return "", false, app.runApp("hermes", "mcp", "add", mcpName, "--url", mcpLoginURL, "--auth", "oauth")
			},
			plan: func(*App) string {
				return `hermes mcp add ` + mcpName + ` --url "` + mcpLoginURL + `" --auth oauth`
			},
		},
		{
			// One file serves the Devin CLI and Devin Desktop, the former Windsurf.
			ID: "devin", Title: "Devin", Aliases: []string{"devin-desktop", "windsurf"},
			found: func(app *App) bool {
				return app.onPath("devin") || exists(app.devinConfig()) || app.hasMacApp("Devin")
			},
			has: func(app *App) bool { return fileHas(app.devinConfig(), mcpMark) },
			add: func(app *App) (string, bool, error) {
				return "sign in: devin mcp login " + mcpName, false,
					app.setServer(app.devinConfig(), []string{"mcpServers", mcpName}, map[string]any{"url": mcpLoginURL, "transport": "http"})
			},
			plan: func(app *App) string {
				return `set mcpServers.` + mcpName + ` = {"url": "` + mcpLoginURL + `", "transport": "http"} in ` + app.devinConfig()
			},
		},
		{
			// Claude's apps (claude.ai, the desktop app) keep a remote server on the person's account: nothing on
			// this machine can add it. The page that adds it is opened, name and address filled in.
			ID: "claude-desktop", Title: "Claude", Aliases: []string{"claude-ai", "claude.ai", "claude-app"},
			found: func(app *App) bool { return app.hasMacApp("Claude") },
			has:   func(*App) bool { return false },
			add: func(app *App) (string, bool, error) {
				link := claudeConnectorLink()
				if app.attended() && app.OpenURL(link) == nil {
					return "in the page that opened: Add, then Connect", true, nil
				}
				return "open, then Add and Connect: " + link, true, nil
			},
			plan: func(*App) string { return "open " + claudeConnectorLink() },
		},
	}
}

func vscodeServer() string {
	raw, _ := json.Marshal(map[string]string{"name": mcpName, "type": "http", "url": mcpURL})
	return string(raw)
}

func copilotServer() map[string]any {
	return map[string]any{"type": "http", "url": mcpURL, "tools": []string{"*"}}
}

func geminiServer() map[string]any {
	return map[string]any{"url": mcpURL, "type": "http", "oauth": map[string]any{"enabled": true}}
}

func claudeConnectorLink() string {
	return "https://claude.ai/customize/connectors?modal=add-custom-connector&connectorName=lobstr.io&connectorUrl=" + url.QueryEscape(mcpURL)
}

func (app *App) codexConfig() string {
	if home := app.Env("CODEX_HOME"); home != "" {
		return filepath.Join(home, "config.toml")
	}
	return filepath.Join(app.Home, ".codex", "config.toml")
}

func (app *App) geminiSettings() string {
	if home := app.Env("GEMINI_CLI_HOME"); home != "" {
		return filepath.Join(home, ".gemini", "settings.json")
	}
	return filepath.Join(app.Home, ".gemini", "settings.json")
}

func (app *App) devinConfig() string {
	return filepath.Join(app.configHome(), "devin", "mcp_config.json")
}

func (app *App) copilotConfig() string {
	if home := app.Env("COPILOT_HOME"); home != "" {
		return filepath.Join(home, "mcp-config.json")
	}
	return filepath.Join(app.Home, ".copilot", "mcp-config.json")
}

// vscodeProfile is the editor's own list of servers, in the default profile.
func (app *App) vscodeProfile() string {
	switch app.OS {
	case "darwin":
		return filepath.Join(app.Home, "Library", "Application Support", "Code", "User", "mcp.json")
	case "windows":
		return filepath.Join(app.Env("APPDATA"), "Code", "User", "mcp.json")
	}
	return filepath.Join(app.configHome(), "Code", "User", "mcp.json")
}

// vscodeNative says whether this VS Code reads Copilot's own file by default: 1.143 and later. A version that
// cannot be read is taken as an earlier one, whose way (`code --add-mcp`) every version still has.
func (app *App) vscodeNative() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := app.Exec(ctx, "code", "--version")
	if err != nil {
		return false
	}
	parts := strings.Split(strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0]), ".")
	if len(parts) < 2 {
		return false
	}
	major, errMajor := strconv.Atoi(parts[0])
	minor, errMinor := strconv.Atoi(parts[1])
	return errMajor == nil && errMinor == nil && (major > 1 || (major == 1 && minor >= 143))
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

// attended says whether a person is at the terminal, to answer an app's questions or see a page open.
func (app *App) attended() bool { return app.InTTY && app.ErrTTY && !app.JSON }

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

// appendTOMLTable adds a table at the end of a TOML file, which is made when it is not there: what the file
// holds, its comments among it, stays as it is. A file that writes the parent table on one line
// (`mcp_servers = {...}`) cannot take a second definition of it: it is left alone.
func appendTOMLTable(file, parent, name, body string) error {
	raw, err := os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	text := string(raw)
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, parent+" =") || strings.HasPrefix(trimmed, parent+"=") {
			return fail("settings_not_appendable", file+" writes "+parent+" on one line: it was left as it is.",
				"Add to it: "+name+" = { "+body+" }")
		}
	}
	mode := os.FileMode(0o600)
	if info, err := os.Stat(file); err == nil {
		mode = info.Mode().Perm()
	}
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	if text != "" {
		text += "\n"
	}
	text += "[" + parent + "." + name + "]\n" + body + "\n"
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	tmp := file + ".lobstr-tmp"
	if err := os.WriteFile(tmp, []byte(text), mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, file); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// runApp runs an app's own command. What it says is shown as it comes when a person is there; otherwise it is kept
// for the error only.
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
		Status string `json:"status"` // added, already, manual, missing, failed, planned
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
			next, manual, err := a.add(app)
			var said *cliError
			switch {
			case errors.As(err, &said):
				r.Status, r.Note = "failed", strings.TrimSpace(said.msg+" "+said.hint)
				failed++
			case err != nil:
				r.Status, r.Note = "failed", err.Error()
				failed++
			case manual:
				r.Status, r.Note = "manual", next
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
			case "manual":
				mark, text = app.paint("33", "→"), r.Note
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
			app.note("%s", app.dim("An app asks you to sign in to lobstr.io the first time a tool needs your account. Any other app: add "+mcpURL))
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
