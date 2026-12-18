package main

const helpConnect = `lobstr connect [app ...] [--dry-run]

Add lobstr.io's MCP server (https://api.lobstr.io/v2/mcp) to the AI apps found on this machine. Each app signs
you in to lobstr.io the first time a tool needs your account: no key to copy.

  lobstr connect              every app found
  lobstr connect cursor       that one
  lobstr connect --dry-run    say what would be run or written, change nothing

Apps: Claude Code, Codex, Cursor, VS Code, Grok, Hermes, Devin. An app with its own command to add a server is
asked through it; for the others one key is set in their settings file, the rest left as it was. Any other app:
add the URL above and sign in when it asks.

To connect an account of a site (Amazon, X...), it is: lobstr accounts connect <site>.
`

func cmdConnect(app *App, argv []string) error {
	args, err := parseArgs(argv, map[string]bool{"profile": true, "country": true, "dry-run": false})
	if err != nil {
		return err
	}
	// `lobstr connect amazon`: a site, not an AI app. The person means their account.
	if len(args.pos) == 1 {
		if _, _, isSite := resolveSite(args.pos[0]); isSite {
			return accountsConnect(app, argv)
		}
	}
	return connectApps(app, args)
}
