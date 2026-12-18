// The lobstr command: lobstr.io from a terminal.
//
//	lobstr login
//	lobstr run google_maps/places/search query="bakeries in Austin, TX" --limit 5
//	lobstr accounts connect amazon
//	lobstr connect
//
// One static binary per platform, no runtime to install. Data goes to stdout (pretty JSON on a terminal, compact
// when piped), what a person reads besides it to stderr. Exit codes: 0, 1 when the API or the machine said no,
// 2 for a mistake in the command line.
package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// version is set at build time (-ldflags "-X main.version=...").
var version = "0.1.0-dev"

const usage = `lobstr %s: lobstr.io from your terminal. Web data API: one call, JSON back.

  lobstr login                           sign in: a code in your browser, no key to copy
  lobstr find <words>                    the operations that fit, with their price
  lobstr get <operation>                 its options, the fields of its records, its errors
  lobstr run <operation> key=value ...   run it: JSON out, a page at a time
  lobstr balance                         your credits

  lobstr accounts connect <site>         connect the account you are signed in to in Chrome
  lobstr accounts                        your connected accounts
  lobstr connect                         add lobstr.io to your AI apps (Claude Code, Cursor, Codex...)

Examples:
  lobstr find google maps
  lobstr run google_maps/places/search query="bakeries in Austin, TX" --limit 5 --fields name,phone
  lobstr accounts connect amazon

More: lobstr runs, lobstr feedback, lobstr whoami, lobstr logout, lobstr update.
Every command takes --help; --json gives data only, for agents and scripts.
Docs: https://docs.lobstr.io/cli
`

type command struct {
	run  func(*App, []string) error
	help string
}

func commands() map[string]command {
	return map[string]command{
		"login":     {cmdLogin, helpLogin},
		"logout":    {cmdLogout, helpLogout},
		"whoami":    {cmdWhoami, helpWhoami},
		"find":      {cmdFind, helpFind},
		"catalog":   {cmdFind, helpFind}, // the SDKs' name for it
		"get":       {cmdGet, helpGet},
		"operation": {cmdGet, helpGet}, // the SDKs' name for it
		"run":       {cmdRun, helpRun},
		"balance":   {cmdBalance, helpBalance},
		"runs":      {cmdRuns, helpRuns},
		"feedback":  {cmdFeedback, helpFeedback},
		"accounts":  {cmdAccounts, fmt.Sprintf(helpAccounts, siteNames())},
		"connect":   {cmdConnect, helpConnect},
		"update":    {cmdUpdate, helpUpdate},
	}
}

func main() {
	os.Exit(newApp().Main(os.Args[1:]))
}

// Main runs the command line and returns its exit code.
func (app *App) Main(argv []string) int {
	args := app.globalFlags(argv)
	if len(args) == 0 {
		fmt.Fprintf(app.Err, usage, version)
		return 2
	}
	switch args[0] {
	case "-V", "--version", "version":
		fmt.Fprintln(app.Out, version)
		return 0
	case "-h", "--help", "help":
		if len(args) > 1 {
			if c, ok := commands()[args[1]]; ok {
				fmt.Fprint(app.Out, c.help)
				return 0
			}
		}
		fmt.Fprintf(app.Out, usage, version)
		return 0
	}
	c, ok := commands()[args[0]]
	if !ok {
		return app.fail(usagef("Unknown command %q.", args[0]))
	}
	for _, a := range args[1:] {
		if a == "--help" || a == "-h" {
			fmt.Fprint(app.Out, c.help)
			return 0
		}
	}
	if err := c.run(app, args[1:]); err != nil {
		return app.fail(err)
	}
	return 0
}

// globalFlags takes --json and --no-color wherever they stand, and returns the rest.
func (app *App) globalFlags(argv []string) []string {
	rest := make([]string, 0, len(argv))
	for _, a := range argv {
		switch a {
		case "--json":
			app.JSON = true
		case "--no-color":
			app.Color = false
		default:
			rest = append(rest, a)
		}
	}
	return rest
}

// fail writes an error as its kind asks and returns the exit code.
func (app *App) fail(err error) int {
	var use *usageError
	if errors.As(err, &use) {
		app.sayError("usage", use.msg, `Run "lobstr --help" for the commands.`, "", "")
		return 2
	}
	var api *APIError
	if errors.As(err, &api) {
		hint := ""
		switch api.Code {
		case "missing_api_key", "invalid_api_key":
			hint = `Sign in with "lobstr login", or set LOBSTR_API_KEY.`
		}
		msg := api.Message
		if api.Code == "missing_api_key" {
			msg = "You are not signed in."
		}
		if api.Param != "" && !strings.Contains(msg, api.Param) {
			msg += " (" + api.Param + ")"
		}
		app.sayError(api.Code, msg, hint, api.DocURL, api.RequestID)
		return 1
	}
	var said *cliError
	if errors.As(err, &said) {
		app.sayError(said.code, said.msg, said.hint, "", "")
		return 1
	}
	if errors.Is(err, errInterrupted) {
		return 130
	}
	if errors.Is(err, errQuiet) {
		return 1
	}
	app.sayError("error", err.Error(), "", "", "")
	return 1
}
