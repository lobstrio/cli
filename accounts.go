package main

import (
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

const helpAccounts = `lobstr accounts connect <site> [--profile <name>] [--country CC] [--wait] [--dry-run]
lobstr accounts [--site <site>]
lobstr accounts rm <id>

Some operations read what a site shows a signed-in member only: they run on your own account of the site.

connect reads the session of the Chrome profile where you are signed in to the site, and connects it to
lobstr.io: no extension, no cookie to copy, no password asked. The site checks the session at once; the account
is kept only once it accepted it. Nothing is printed nor written to disk.

  lobstr accounts connect amazon          the Amazon store you are signed in to
  lobstr accounts connect amazon.fr       that store
  lobstr accounts connect x --profile Work

  --profile <name>   the Chrome profile to read, when several are signed in (its name, or "Profile 4")
  --country CC       the country you use the account from (FR, US); the one you connect from when left out
  --wait             not signed in: open the site in Chrome and wait for the sign-in, even without a terminal
  --dry-run          say what would be sent (names only), read no value, send nothing

Not signed in to the site? lobstr opens it in your Chrome, you sign in as usual, and the session goes on its own.

Sites: %s.
On macOS the first connection asks for your Mac password (Chrome's cookies are locked with a key in your
keychain): choose "Always Allow" and the next ones are instant.
`

func cmdAccounts(app *App, argv []string) error {
	sub := "list"
	if len(argv) > 0 {
		switch argv[0] {
		case "list", "ls":
			argv = argv[1:]
		case "connect", "add", "sync":
			sub, argv = "connect", argv[1:]
		case "rm", "remove", "delete", "disconnect":
			sub, argv = "rm", argv[1:]
		default:
			if !strings.HasPrefix(argv[0], "--") {
				return usagef("lobstr accounts takes connect, rm or nothing: got %q.", argv[0])
			}
		}
	}
	switch sub {
	case "connect":
		return accountsConnect(app, argv)
	case "rm":
		return accountsRemove(app, argv)
	}
	return accountsList(app, argv)
}

// account is a connected account as the API says it.
type account struct {
	ID          string  `json:"id"`
	Site        string  `json:"site"`
	Name        string  `json:"name"`
	Status      string  `json:"status"`
	Country     string  `json:"country"`
	Email       string  `json:"email"`
	PausedUntil *string `json:"paused_until"`
	LastUsedAt  *string `json:"last_used_at"`
	CreatedAt   *string `json:"created_at"`
}

func (a *API) accounts(site string) ([]account, []byte, error) {
	query := url.Values{}
	if site != "" {
		query.Set("site", site)
	}
	raw, err := a.get("/v2/accounts", query, true)
	if err != nil {
		return nil, nil, err
	}
	var list struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, nil, fmt.Errorf("the API's answer is not the JSON we read: %w", err)
	}
	out := make([]account, 0, len(list.Data))
	for _, item := range list.Data {
		var a account
		if json.Unmarshal(item, &a) == nil {
			out = append(out, a)
		}
	}
	if list.Data == nil {
		list.Data = []json.RawMessage{}
	}
	joined, _ := json.Marshal(list.Data)
	return out, joined, nil
}

// --- list -----------------------------------------------------------------------------------------------------------

func accountsList(app *App, argv []string) error {
	args, err := parseArgs(argv, map[string]bool{"site": true})
	if err != nil {
		return err
	}
	if len(args.pos) > 0 {
		return usagef("lobstr accounts takes connect, rm or nothing: got %q.", args.pos[0])
	}
	site := ""
	if args.has("site") {
		s, _, ok := resolveSite(args.flags["site"])
		if !ok {
			return usagef("No site named %q. Accounts connect to: %s.", args.flags["site"], siteNames())
		}
		site = s.ID
	}
	accounts, raw, err := app.api().accounts(site)
	if err != nil {
		return err
	}
	if !app.human() {
		app.printJSON(raw)
		return nil
	}
	if len(accounts) == 0 {
		app.note("No connected account yet. Connect the one you are signed in to in Chrome: lobstr accounts connect <site> (%s).", siteNames())
		return nil
	}
	rows := make([][]string, 0, len(accounts))
	for _, a := range accounts {
		name := a.Name
		if name == "" {
			name = a.Email
		}
		status := a.Status
		if a.Status == "paused" && a.PausedUntil != nil {
			status += " until " + strings.Replace(strings.TrimSuffix(*a.PausedUntil, "Z"), "T", " ", 1) + " UTC"
		}
		rows = append(rows, []string{a.ID, a.Site, name, status, a.Country, ago(a.LastUsedAt, app.Now())})
	}
	app.table([]string{"ID", "SITE", "NAME", "STATUS", "COUNTRY", "LAST USED"}, rows)
	return nil
}

// ago writes a moment as how long ago it was.
func ago(at *string, now time.Time) string {
	if at == nil || *at == "" {
		return "never"
	}
	t, err := time.Parse(time.RFC3339, *at)
	if err != nil {
		return *at
	}
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	}
	return fmt.Sprintf("%d days ago", int(d.Hours()/24))
}

// --- rm -------------------------------------------------------------------------------------------------------------

func accountsRemove(app *App, argv []string) error {
	args, err := parseArgs(argv, map[string]bool{})
	if err != nil {
		return err
	}
	if len(args.pos) != 1 {
		return usagef("Which account? As: lobstr accounts rm acc_... (lobstr accounts lists them).")
	}
	id := args.pos[0]
	raw, _, err := app.api().do(call{method: "DELETE", path: "/v2/accounts/" + url.PathEscape(id), auth: true, idempotent: true})
	if err != nil {
		return err
	}
	app.forgetAccount(id)
	if app.human() {
		fmt.Fprintf(app.Out, "%s Removed %s.\n", app.ok(), id)
		return nil
	}
	app.printJSON(raw)
	return nil
}

// --- connect --------------------------------------------------------------------------------------------------------

// session is a place where someone is signed in: a site's target in a browser's profile.
type session struct {
	profile Profile
	target  Target
	jar     *jar
}

func (s session) label(site Site) string {
	if len(site.Targets) > 1 {
		return s.target.Label + ", profile " + s.profile.Label()
	}
	return "profile " + s.profile.Label()
}

func accountsConnect(app *App, argv []string) error {
	args, err := parseArgs(argv, map[string]bool{"profile": true, "country": true, "dry-run": false, "wait": false})
	if err != nil {
		return err
	}
	if len(args.pos) != 1 {
		return usagef("Which site? As: lobstr accounts connect amazon. Sites: %s.", siteNames())
	}
	site, only, ok := resolveSite(args.pos[0])
	if !ok {
		return usagef("No site named %q. Accounts connect to: %s.", args.pos[0], siteNames())
	}
	country := strings.ToUpper(args.flags["country"])
	if args.has("country") && (len(country) != 2 || strings.Trim(country, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "") {
		return usagef("--country takes two letters, as FR or US.")
	}
	if site.NotFromDisk != "" {
		return fail("not_from_disk", site.Title+" accounts do not connect from here yet. "+site.NotFromDisk,
			"Connect it with the lobstr.io extension: https://docs.lobstr.io/accounts")
	}
	dry := args.has("dry-run")
	// A person at the terminal, or an agent that said so, is waited for: the site opens in Chrome for them to sign
	// in. Anything else is told what to do, at once.
	waits := !dry && (args.has("wait") || app.attended())
	api := app.api()
	if !dry && api.key == "" {
		return &APIError{Status: 401, Code: "missing_api_key"}
	}
	browser, err := app.chrome()
	if err != nil {
		return err
	}
	look, err := app.lookFor(browser, site, only, args.flags["profile"])
	if err != nil {
		return err
	}

	// What the API already knows, asked while the keychain answers: it also opens the connection the POST reuses.
	type heldAnswer struct {
		accounts []account
		err      error
	}
	heldCh := make(chan heldAnswer, 1)
	readyCh := make(chan []string, 1)
	if !dry {
		go func() {
			accounts, _, err := api.accounts(site.ID)
			heldCh <- heldAnswer{accounts, err}
		}()
		go func() { readyCh <- app.operationsFor(api, site.ID) }()
	}

	// Who is signed in, by the names of the cookies first: they need no key. Where a site gives its login cookies to
	// visitors too (Pinterest's `_auth` is 0 for a visitor, 1 for a member), the values say it: the key is asked for
	// then, and otherwise only once a session is chosen. A dry run reads names only.
	var keys storeKeys
	unlock := func() error {
		if keys == nil {
			k, err := app.keys(browser)
			if err != nil {
				return err
			}
			keys = k
		}
		return nil
	}
	found, err := app.sessionsIn(look, nil)
	if err != nil {
		return err
	}
	if len(found) > 0 && !dry && site.byValue() {
		if err := unlock(); err != nil {
			return err
		}
		if found, err = app.sessionsIn(look, keys); err != nil {
			return err
		}
	}
	if len(found) == 0 {
		target, err := look.toOpen(site)
		if err != nil {
			return err
		}
		profile := look.profiles[0]
		if dry {
			return app.sayDryRunSignIn(site, target, profile)
		}
		if !waits {
			return notSignedIn(browser, site, look, target)
		}
		if err := unlock(); err != nil {
			return err
		}
		s, err := app.waitForSignIn(browser, profile, site, target, keys, nil)
		if err != nil {
			return err
		}
		found = []session{s}
	}
	chosen, err := app.choose(site, found)
	if err != nil {
		return err
	}
	headers, err := app.identity(chosen.profile)
	if err != nil {
		return err
	}
	if dry {
		return app.sayDryRun(site, chosen, headers)
	}
	if err := unlock(); err != nil {
		return err
	}
	held := <-heldCh
	if held.err != nil {
		return held.err
	}
	again := app.sameAccount(site, chosen, held.accounts)

	// The time a connection takes is the machine's and the site's: from here, once a session is there.
	started := app.Now()
	raw, code, err := app.connectSession(api, site, chosen, keys, headers, country, again)
	var refused *APIError
	if errors.As(err, &refused) && refused.Code == "invalid_cookies" && waits {
		// The site says no one is signed in with these cookies (signed out on another device, or expired): the person
		// signs in again in the window that opens, and the new session goes.
		app.note("%s", site.Title+" says this session is signed out.")
		s, werr := app.waitForSignIn(browser, chosen.profile, site, chosen.target, keys, chosen.jar)
		if werr != nil {
			return werr
		}
		chosen, started = s, app.Now()
		raw, code, err = app.connectSession(api, site, chosen, keys, headers, country, again)
	}
	if err != nil {
		return connectHint(err, site, chosen)
	}
	var connected account
	if err := json.Unmarshal(raw, &connected); err != nil || connected.ID == "" {
		return fmt.Errorf("the API's answer is not the account we read")
	}
	app.rememberAccount(site, chosen, connected.ID)
	if !app.human() {
		app.printJSON(raw)
		return nil
	}
	// One fact a line, the labels in a column: what was connected, and how to name it in a call.
	verb := "connected"
	if code == 200 {
		verb = "connected again"
	}
	fmt.Fprintf(app.Out, "%s %s %s in %s\n\n", app.ok(), site.Title, verb, seconds(app.Now().Sub(started)))
	name := firstOf(connected.Name, connected.Email)
	rows := [][2]string{}
	if name != "" {
		rows = append(rows, [2]string{"Account", name})
	}
	if len(site.Targets) > 1 && !strings.Contains(name, chosen.target.Label) {
		rows = append(rows, [2]string{"Store", chosen.target.Label})
	}
	rows = append(rows, [2]string{"ID", connected.ID})
	for _, row := range rows {
		fmt.Fprintf(app.Out, "  %s%s%s\n", app.dim(row[0]), strings.Repeat(" ", 10-len(row[0])), row[1])
	}
	if ready := <-readyCh; len(ready) > 0 {
		more := ""
		if len(ready) > 4 {
			more, ready = fmt.Sprintf(" and %d more (lobstr find %s)", len(ready)-4, site.ID), ready[:4]
		}
		app.note("\n  %s", app.dim("Runs on it: "+strings.Join(ready, ", ")+more))
	}
	return nil
}

// connectSession sends one session to POST /v2/accounts: its cookies opened, the browser's identity, and the
// account it was connected as when that is known (asked again as its own when the site says it is another login).
func (app *App) connectSession(api *API, site Site, s session, keys storeKeys, headers map[string]string, country, again string) ([]byte, int, error) {
	cookies := make([]map[string]string, 0, len(s.jar.Cookies))
	for _, c := range s.jar.Cookies {
		value, err := keys.open(c, s.jar.Meta)
		if err != nil {
			hint := "Quit and reopen " + s.profile.Browser.Title + ", then run this again."
			if !errors.Is(err, errWrongKey) {
				hint = "Connect the account with the lobstr.io extension or the API: https://docs.lobstr.io/accounts"
			}
			return nil, 0, fail("cookies_unreadable", fmt.Sprintf("%s's cookies could not be read: %v.", s.profile.Browser.Title, err), hint)
		}
		if value != "" {
			cookies = append(cookies, map[string]string{"name": c.Name, "value": value, "domain": c.Host})
		}
	}
	body := map[string]any{"site": site.ID, "cookies": cookies, "headers": headers}
	if country != "" {
		body["country"] = country
	}
	if again != "" {
		body["account"] = again
	}
	status := ""
	if app.ErrTTY && !app.JSON {
		status = app.dim("Checking with " + site.Title + "…")
		fmt.Fprint(app.Err, status)
	}
	defer func() {
		if status != "" {
			fmt.Fprint(app.Err, "\r\x1b[K")
		}
	}()
	send := func() ([]byte, int, error) {
		return api.do(call{method: "POST", path: "/v2/accounts", body: body, auth: true, timeout: 150 * time.Second})
	}
	raw, code, err := send()
	var refused *APIError
	if errors.As(err, &refused) && refused.Code == "invalid_account" && again != "" {
		delete(body, "account") // the account named is another login's: these cookies connect as their own
		raw, code, err = send()
	}
	return raw, code, err
}

func firstOf(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// connectHint adds, to the API's refusal of a connection, what to do on this machine.
func connectHint(err error, site Site, s session) error {
	var api *APIError
	if !errors.As(err, &api) {
		return err
	}
	switch api.Code {
	case "invalid_cookies":
		return fail(api.Code, api.Message, "Open "+s.target.SignIn+" in Chrome ("+s.profile.Label()+"), check you are signed in, then run this again.")
	case "country_required":
		return fail(api.Code, api.Message, "Say it: lobstr accounts connect "+site.ID+" --country US")
	}
	return err
}

// look is where a site's sessions are looked for: the profiles (the one named, or every one, the one used last
// first) and the site's targets (the one named, or every one).
type look struct {
	browser  Browser
	profiles []Profile
	targets  []Target
	named    bool // a profile was named
}

func (app *App) lookFor(b Browser, site Site, only, profileName string) (look, error) {
	profiles := b.profiles()
	if len(profiles) == 0 {
		return look{}, fail("browser_not_found", b.Title+" has no profile with cookies on this machine.", "Open "+b.Title+" once, then run this again.")
	}
	if profileName != "" {
		matched := matchProfiles(profiles, profileName)
		if len(matched) == 0 {
			names := []string{}
			for _, p := range profiles {
				names = append(names, strconv.Quote(p.Label()))
			}
			return look{}, usagef("No %s profile named %q. Profiles: %s.", b.Title, profileName, strings.Join(names, ", "))
		}
		profiles = matched
	}
	var targets []Target
	for _, t := range site.Targets {
		if only == "" || t.Label == only {
			targets = append(targets, t)
		}
	}
	return look{browser: b, profiles: profiles, targets: targets, named: profileName != ""}, nil
}

// sessionsIn finds where someone is signed in: each login cookie there and unexpired, and, with the key, the values
// that say a member and not a visitor. Without a key (a dry run), names only.
func (app *App) sessionsIn(l look, keys storeKeys) ([]session, error) {
	var hosts []string
	for _, t := range l.targets {
		hosts = append(hosts, t.Hosts...)
	}
	var out []session
	var unreadable error
	read := 0
	for _, p := range l.profiles {
		all, err := readJar(p.cookiesPath(), hosts, app.Now())
		if err != nil {
			unreadable = err
			continue
		}
		read++
		for _, t := range l.targets {
			if own := all.forHosts(t.Hosts); signedIn(own, t, keys) {
				out = append(out, session{profile: p, target: t, jar: own})
			}
		}
	}
	if read == 0 && unreadable != nil {
		return nil, fail("cookies_unreadable", fmt.Sprintf("%s's cookies could not be read: %v.", l.browser.Title, unreadable), "")
	}
	return out, nil
}

// signedIn says whether a jar holds a member's session: every login cookie, and the values a member has.
func signedIn(j *jar, t Target, keys storeKeys) bool {
	if !j.has(t.Login) {
		return false
	}
	if keys == nil {
		return true
	}
	for name, want := range t.Member {
		ok := false
		for _, c := range j.Cookies {
			if c.Name == name {
				if value, err := keys.open(c, j.Meta); err == nil && value == want {
					ok = true
				}
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

// toOpen is the place to sign in when no one is: the site's, or for a site of several places (Amazon's stores)
// the one named.
func (l look) toOpen(site Site) (Target, error) {
	if len(l.targets) == 1 {
		return l.targets[0], nil
	}
	return Target{}, usagef("No %s store is signed in in %s. Which one? As: lobstr accounts connect %s (or amazon.co.uk, amazon.de...).",
		site.Title, l.browser.Title, l.targets[0].Label)
}

func notSignedIn(b Browser, site Site, l look, t Target) error {
	where := b.Title
	if l.named {
		where += ", profile " + l.profiles[0].Label()
	}
	return fail("not_signed_in", "No "+site.Title+" session in "+where+".",
		"Run it in a terminal and lobstr opens "+site.Title+" in "+b.Title+" for you to sign in (an agent: add --wait). Or sign in at "+t.SignIn+" first.")
}

// sameLogin says whether two jars hold the very same login: their login cookies as stored, unchanged.
func sameLogin(a, b *jar, t Target) bool {
	stored := func(j *jar) string {
		var parts []string
		for _, name := range t.Login {
			for _, c := range j.Cookies {
				if c.Name == name {
					parts = append(parts, name+"="+string(c.Enc)+c.Plain)
				}
			}
		}
		return strings.Join(parts, "\x00")
	}
	return stored(a) == stored(b)
}

// forHosts keeps the cookies the browser sends these hosts, in the jar's order.
func (j *jar) forHosts(hosts []string) *jar {
	keys := map[string]bool{}
	for _, h := range hosts {
		for _, k := range hostKeys(h) {
			keys[k] = true
		}
	}
	out := &jar{Meta: j.Meta}
	for _, c := range j.Cookies {
		if keys[c.Host] {
			out.Cookies = append(out.Cookies, c)
		}
	}
	return out
}

func matchProfiles(profiles []Profile, name string) []Profile {
	want := strings.ToLower(strings.TrimSpace(name))
	var exact, partial []Profile
	for _, p := range profiles {
		switch {
		case strings.ToLower(p.Dir) == want || strings.ToLower(p.Name) == want || (p.Email != "" && strings.ToLower(p.Email) == want):
			exact = append(exact, p)
		case strings.Contains(strings.ToLower(p.Name), want):
			partial = append(partial, p)
		}
	}
	if len(exact) > 0 {
		return exact
	}
	return partial
}

// choose picks the session to connect: the only one, or the one the person picks; when nobody is there to pick,
// the choices are said with the way to name one.
func (app *App) choose(site Site, found []session) (session, error) {
	if len(found) == 1 {
		return found[0], nil
	}
	labels := make([]string, len(found))
	for i, s := range found {
		labels[i] = strings.TrimPrefix(s.label(site), "profile ")
	}
	if !(app.InTTY && app.ErrTTY) || app.JSON {
		example := `lobstr accounts connect ` + site.ID + ` --profile "` + firstOf(found[0].profile.Name, found[0].profile.Dir) + `"`
		if len(site.Targets) > 1 {
			example = `lobstr accounts connect ` + found[0].target.Label + ` --profile "` + firstOf(found[0].profile.Name, found[0].profile.Dir) + `"`
		}
		return session{}, fail("several_sessions", fmt.Sprintf("%s is signed in in %d places in Chrome: %s.", site.Title, len(found), strings.Join(labels, "; ")),
			"Name one: "+example)
	}
	fmt.Fprintf(app.Err, "%s is signed in in %d places in Chrome:\n", site.Title, len(found))
	for i, label := range labels {
		fmt.Fprintf(app.Err, "  %d. %s\n", i+1, label)
	}
	answer := app.ask("Which one? [1] ")
	if answer == "" {
		return found[0], nil
	}
	n, err := strconv.Atoi(answer)
	if err != nil || n < 1 || n > len(found) {
		return session{}, usagef("Pick a number from 1 to %d.", len(found))
	}
	return found[n-1], nil
}

// sayDryRun says what a connection would send: names, never a value.
func (app *App) sayDryRun(site Site, s session, headers map[string]string) error {
	names := make([]string, 0, len(s.jar.Cookies))
	for _, c := range s.jar.Cookies {
		names = append(names, c.Name)
	}
	if !app.human() {
		app.printValue(map[string]any{"dry_run": true, "site": site.ID, "target": s.target.Label, "values_checked": false, "browser": s.profile.Browser.ID,
			"profile": s.profile.Dir, "profile_name": s.profile.Name, "cookies": names, "headers": headers})
		return nil
	}
	fmt.Fprintf(app.Out, "Would connect %s (%s) from %s, profile %s.\n", site.Title, s.target.Label, s.profile.Browser.Title, s.profile.Label())
	fmt.Fprintf(app.Out, "  %s: %s\n", plural(float64(len(names)), "cookie"), strings.Join(names, ", "))
	for _, name := range []string{"user-agent", "accept-language", "sec-ch-ua", "sec-ch-ua-platform", "sec-ch-ua-full-version-list", "sec-ch-ua-platform-version"} {
		if v, ok := headers[name]; ok {
			fmt.Fprintf(app.Out, "  %s: %s\n", name, v)
		}
	}
	if site.byValue() {
		fmt.Fprintln(app.Out, app.dim("Whether these are a member's or a visitor's cookies is in their values: a dry run does not read them."))
	}
	fmt.Fprintln(app.Out, app.dim("Nothing was read from the keychain, nothing was sent."))
	return nil
}

// operationsFor lists the operations that run on an account of the site; nothing when the catalog does not answer.
func (app *App) operationsFor(api *API, site string) []string {
	entries, err := api.catalog()
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.Requires.Account == site {
			out = append(out, e.ID)
		}
	}
	return out
}

// --- which account a session was connected as ------------------------------------------------------------------------

// connection remembers which account a browser's session was connected as (ids and names, never a secret), so
// connecting it again names the account: the site is then asked from that account's own IP, not a new one.
type connection struct {
	Site    string `json:"site"`
	Target  string `json:"target"`
	Browser string `json:"browser"`
	Profile string `json:"profile"`
	Account string `json:"account"`
}

func (app *App) connectionsPath() string { return filepath.Join(app.lobstrDir(), "accounts.json") }

func (app *App) connections() []connection {
	var out []connection
	if raw, err := os.ReadFile(app.connectionsPath()); err == nil {
		_ = json.Unmarshal(raw, &out)
	}
	return out
}

func (app *App) saveConnections(list []connection) {
	if os.MkdirAll(app.lobstrDir(), 0o700) != nil {
		return
	}
	raw, _ := json.MarshalIndent(list, "", "  ")
	_ = os.WriteFile(app.connectionsPath(), append(raw, '\n'), 0o600)
}

// sameAccount says which held account this session is, when that is known: the one it was connected as from here
// before, or, on a site with one place to sign in, the only account held (as the app does).
func (app *App) sameAccount(site Site, s session, held []account) string {
	exists := map[string]bool{}
	for _, a := range held {
		exists[a.ID] = true
	}
	for _, c := range app.connections() {
		if c.Site == site.ID && c.Target == s.target.Label && c.Browser == s.profile.Browser.ID && c.Profile == s.profile.Dir && exists[c.Account] {
			return c.Account
		}
	}
	if len(site.Targets) == 1 && len(held) == 1 {
		return held[0].ID
	}
	return ""
}

func (app *App) rememberAccount(site Site, s session, id string) {
	var kept []connection
	for _, c := range app.connections() {
		if !(c.Site == site.ID && c.Target == s.target.Label && c.Browser == s.profile.Browser.ID && c.Profile == s.profile.Dir) {
			kept = append(kept, c)
		}
	}
	app.saveConnections(append(kept, connection{site.ID, s.target.Label, s.profile.Browser.ID, s.profile.Dir, id}))
}

func (app *App) forgetAccount(id string) {
	list := app.connections()
	var kept []connection
	for _, c := range list {
		if c.Account != id {
			kept = append(kept, c)
		}
	}
	if len(kept) != len(list) {
		app.saveConnections(kept)
	}
}
