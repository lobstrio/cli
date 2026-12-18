# lobstr.io CLI

lobstr.io from your terminal. Web data API: one call, JSON back in seconds, the same fields every time.

```bash
curl -fsSL https://lobstr.io/install | sh
```

One binary for macOS and Linux, nothing else to install. Then:

```bash
lobstr login                       # a code in your browser, no key to copy
lobstr find google maps            # the operations that fit, with their price
lobstr run google_maps/places/search query="bakeries in Austin, TX" --limit 5 --fields name,phone
```

The free plan has 100 credits a month, no card.

## Run an operation

```bash
lobstr find reviews                              # every operation that holds the word
lobstr get google_maps/reviews/list              # its options, the fields of its records, its errors
lobstr run google_maps/reviews/list place=ChIJCar0f49ZwokR6ozLV-dHNTE --all --max-records 100 --jsonl
```

Options are `key=value`: the value is read as JSON when it is valid JSON (`5`, `true`, `["a","b"]`), else as a
string; dotted keys nest (`near.lat=30.27`). A call returns one page; `--all` follows every page (each page is a
call, at the operation's price), up to `--max-records`.

Output is JSON on stdout: indented on a terminal, on one line when piped, one record a line with `--jsonl`. What a
person reads besides it (credits spent, credits left) goes to stderr.

## Connect an account in a second

Some operations read what a site shows a signed-in member only (a product's reviews on Amazon, a seller's phone on
Leboncoin, your X bookmarks): they run on your own account of the site. If you are signed in to the site in Chrome,
one command connects it:

```bash
lobstr accounts connect amazon
```

```text
✓ Amazon connected in 1.4 s

  Account   Ada (amazon.com, A2C4E6G8I0K2M4)
  ID        acc_7hq2kd5w3b6x4n2m

  Runs on it: amazon/reviews/list
```

No extension to install, no cookie to copy, no password asked. `lobstr accounts` lists your connected accounts,
`lobstr accounts rm <id>` removes one.

What happens, exactly:

1. lobstr looks in Chrome's profiles for the one signed in to the site. Cookie names are readable without any key.
   When several profiles are signed in, it asks which (`--profile`). When none is, it opens the site in your Chrome:
   you sign in as usual, with your saved passwords, and lobstr goes on by itself once Chrome has saved the sign-in
   (within 30 seconds). An agent asks for that wait with `--wait`.
2. It reads that site's cookies, and only that site's, from Chrome's store, opened read-only. Their values are
   locked with a key your system keeps: on macOS the system asks for your Mac password the first time (choose
   "Always Allow" and the next times are instant).
3. It sends them to `POST /v2/accounts` over HTTPS with the browser's identity (its user agent, languages and client
   hints), so the account's calls say the browser the session was given to. The site checks the session at once;
   the account is kept only once it accepted it.

Nothing of the session is printed or written to disk by lobstr. `--dry-run` shows what would be sent (names only)
without reading a value or sending anything. On lobstr.io's side a session is encrypted at rest and never answered
by the API. Your password never leaves your browser: lobstr never sees it.

Sites: Amazon (each country store is its own account: `amazon.fr`, `amazon.co.uk`...), Facebook, Leboncoin,
Pinterest, X. LinkedIn and Sales Navigator connect through the
[lobstr.io extension](https://docs.lobstr.io/accounts) for now.

## Add lobstr.io to your AI apps

```bash
lobstr connect
```

```text
✓ Claude Code  added · sign in: claude mcp login lobstr-io
✓ Codex        already there
✓ Cursor       added · restart Cursor, then Connect on lobstr-io in its MCP settings
✓ VS Code      added
```

Finds the AI apps on your machine and adds lobstr.io's MCP server, `https://api.lobstr.io/v2/mcp`, to each: Claude
Code, Codex, Cursor, VS Code, Gemini CLI, Grok, Hermes, Devin, and Claude (its connector page opens, filled in).
Each app signs you in to lobstr.io the first time a tool needs your account: no key to copy.

Each app is given the server the way its own documentation says: through its own command, or by one key set in its
settings file, the rest left as it was (a file with comments is left alone, and you are shown what to add).
`lobstr connect cursor` does one app; `--dry-run` says what would be run or written and changes nothing. Any other
app: add the URL and sign in when it asks.

## For agents

Every command works without a terminal: `--json` gives data only, on one line, and errors as
`{"error": {"code", "message", "hint"}}` on stderr. Exit codes: `0`, `1` when the API or the machine said no, `2` for
a mistake in the command line. An agent signs its person in with `lobstr login <email> --no-browser --json`: it
prints the link and the 6-digit code to hand over, then waits. `LOBSTR_API_KEY`, when set, is used before the key
`lobstr login` kept.

The same API as code: [Python and Node SDKs](https://docs.lobstr.io/sdks). The whole catalog, written for agents:
[api.lobstr.io/v2/catalog.md](https://api.lobstr.io/v2/catalog.md).

## Build

```bash
go test ./...
sh scripts/build.sh 0.1.0    # every platform, into dist/, with SHA256SUMS
```

One external library (a pure Go SQLite, to read Chrome's cookie store); HTTP, JSON and the cryptography are Go's own.

[Docs](https://docs.lobstr.io/cli) · [Catalog](https://api.lobstr.io/v2/catalog.md) · [API key](https://app.lobstr.io/dashboard/api) · Apache 2.0
