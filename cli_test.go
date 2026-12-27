package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// --- a machine made for the test -------------------------------------------------------------------------------------

const testPassword = "peanut-butter-test-key=="

type machine struct {
	t       *testing.T
	app     *App
	out     *bytes.Buffer
	err     *bytes.Buffer
	env     map[string]string
	chrome  string
	execs   []string
	mu      sync.Mutex
	posts   []map[string]any // bodies of POST /v2/accounts
	held    []map[string]any // what GET /v2/accounts answers
	answer  func(body map[string]any, n int) (int, any)
	deletes []string
}

func newMachine(t *testing.T) *machine {
	t.Helper()
	m := &machine{t: t, out: &bytes.Buffer{}, err: &bytes.Buffer{}, env: map[string]string{}}
	home := t.TempDir()
	m.chrome = filepath.Join(home, "chrome")
	must(t, os.MkdirAll(m.chrome, 0o700))
	must(t, os.WriteFile(filepath.Join(m.chrome, "Last Version"), []byte("159.0.8154.60"), 0o600))
	server := httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(server.Close)
	m.env["LOBSTR_API_URL"] = server.URL
	m.env["LOBSTR_API_KEY"] = "test-key"
	m.env["LOBSTR_CHROME_DIR"] = m.chrome
	m.env["LOBSTR_HOME"] = filepath.Join(home, ".lobstr")
	m.env["LOBSTR_APPS_DIR"] = filepath.Join(home, "Applications")
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	m.app = &App{
		In: strings.NewReader(""), Out: m.out, Err: m.err,
		Env:   func(k string) string { return m.env[k] },
		Home:  home,
		OS:    "darwin",
		HTTP:  server.Client(),
		Now:   func() time.Time { return now },
		Sleep: func(time.Duration) {},
		Exec: func(_ context.Context, name string, args ...string) ([]byte, error) {
			m.mu.Lock()
			m.execs = append(m.execs, name)
			m.mu.Unlock()
			switch filepath.Base(name) {
			case "security":
				return []byte(testPassword + "\n"), nil
			case "sw_vers":
				return []byte("26.6.2\n"), nil
			case "system_profiler":
				return []byte(screens), nil
			}
			return nil, fmt.Errorf("no %s here", name)
		},
		LookPath:  func(name string) (string, error) { return "", fmt.Errorf("no %s here", name) },
		OpenURL:   func(string) error { return nil },
		LocalZone: func() (string, error) { return "Asia/Jerusalem", nil },
	}
	m.answer = func(body map[string]any, n int) (int, any) {
		return 201, map[string]any{"object": "account", "id": "acc_new", "site": body["site"], "name": "Ada", "status": "ok", "country": "FR"}
	}
	return m
}

func (m *machine) serve(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	write := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	switch {
	case r.Method == "GET" && r.URL.Path == "/v2/catalog":
		write(200, map[string]any{"data": []map[string]any{
			{"id": "amazon/reviews/list", "title": "List a product's reviews", "price": map[string]any{"credits_per_call": 1}, "requires": map[string]any{"account": "amazon"}, "site": map[string]any{"title": "Amazon"}},
			{"id": "google_maps/places/search", "title": "Search places", "price": map[string]any{"credits_per_call": 1}, "site": map[string]any{"title": "Google Maps"}},
		}})
	case r.Method == "GET" && r.URL.Path == "/v2/accounts":
		if r.Header.Get("Authorization") != "Bearer test-key" {
			write(401, map[string]any{"error": map[string]any{"code": "invalid_api_key", "message": "This API key is not valid."}})
			return
		}
		held := m.held
		if held == nil {
			held = []map[string]any{}
		}
		write(200, map[string]any{"object": "list", "data": held, "has_more": false})
	case r.Method == "POST" && r.URL.Path == "/v2/accounts":
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		m.posts = append(m.posts, body)
		status, v := m.answer(body, len(m.posts))
		write(status, v)
	case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/v2/accounts/"):
		id := strings.TrimPrefix(r.URL.Path, "/v2/accounts/")
		m.deletes = append(m.deletes, id)
		write(200, map[string]any{"object": "account", "id": id, "deleted": true})
	default:
		write(404, map[string]any{"error": map[string]any{"code": "not_found", "message": "No such route."}})
	}
}

func (m *machine) run(args ...string) int {
	m.out.Reset()
	m.err.Reset()
	return m.app.Main(args)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// --- a Chrome profile made for the test ------------------------------------------------------------------------------

type testCookie struct {
	host, name, value, path string
	created                 int64
	expired, partitioned    bool
	clear                   bool // kept in the clear (`value`), as very old cookies are
}

// encrypt writes a value as Chrome on macOS does: v10, AES-128-CBC, IV of 16 spaces, the host's SHA-256 first.
func encrypt(t *testing.T, password, host, value string) []byte {
	t.Helper()
	digest := sha256.Sum256([]byte(host))
	plain := append(digest[:], []byte(value)...)
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	plain = append(plain, bytes.Repeat([]byte{byte(pad)}, pad)...)
	block, err := aes.NewCipher(deriveKey([]byte(password), 1003))
	must(t, err)
	out := make([]byte, len(plain))
	cipher.NewCBCEncrypter(block, bytes.Repeat([]byte(" "), aes.BlockSize)).CryptBlocks(out, plain)
	return append([]byte("v10"), out...)
}

func (m *machine) profile(dir, name string, cookies ...testCookie) {
	t := m.t
	t.Helper()
	root := filepath.Join(m.chrome, dir)
	must(t, os.MkdirAll(root, 0o700))
	must(t, os.WriteFile(filepath.Join(root, "Preferences"), []byte(`{"intl":{"accept_languages":"fr-FR,fr,en-US,en"}}`), 0o600))
	db, err := sql.Open("sqlite", filepath.Join(root, "Cookies"))
	must(t, err)
	defer db.Close()
	for _, stmt := range []string{
		`CREATE TABLE meta(key LONGVARCHAR NOT NULL UNIQUE PRIMARY KEY, value LONGVARCHAR)`,
		`INSERT INTO meta VALUES('version','24')`,
		`CREATE TABLE cookies(creation_utc INTEGER NOT NULL, host_key TEXT NOT NULL, top_frame_site_key TEXT NOT NULL, name TEXT NOT NULL,
			value TEXT NOT NULL, encrypted_value BLOB NOT NULL, path TEXT NOT NULL, expires_utc INTEGER NOT NULL, is_secure INTEGER NOT NULL,
			is_httponly INTEGER NOT NULL, last_access_utc INTEGER NOT NULL, has_expires INTEGER NOT NULL, is_persistent INTEGER NOT NULL,
			priority INTEGER NOT NULL, samesite INTEGER NOT NULL, source_scheme INTEGER NOT NULL, source_port INTEGER NOT NULL,
			last_update_utc INTEGER NOT NULL, source_type INTEGER NOT NULL, has_cross_site_ancestor INTEGER NOT NULL)`,
	} {
		_, err := db.Exec(stmt)
		must(t, err)
	}
	now := chromeTime(m.app.Now())
	for i, c := range cookies {
		path := c.path
		if path == "" {
			path = "/"
		}
		created := c.created
		if created == 0 {
			created = now - int64(len(cookies)-i)*1_000_000
		}
		expires := now + 86400*1_000_000
		if c.expired {
			expires = now - 1_000_000
		}
		partition := ""
		if c.partitioned {
			partition = "https://other.example"
		}
		value, enc := "", encrypt(t, testPassword, c.host, c.value)
		if c.clear {
			value, enc = c.value, nil
		}
		_, err := db.Exec(`INSERT INTO cookies VALUES(?,?,?,?,?,?,?,?,1,1,?,1,1,1,0,2,443,?,0,0)`,
			created, c.host, partition, c.name, value, enc, path, expires, now, now)
		must(t, err)
	}
	// Local State names the profiles, as Chrome does.
	statePath := filepath.Join(m.chrome, "Local State")
	state := map[string]any{"profile": map[string]any{"info_cache": map[string]any{}, "last_used": "Default"}}
	if raw, err := os.ReadFile(statePath); err == nil {
		_ = json.Unmarshal(raw, &state)
	}
	state["profile"].(map[string]any)["info_cache"].(map[string]any)[dir] = map[string]any{"name": name}
	raw, _ := json.Marshal(state)
	must(t, os.WriteFile(statePath, raw, 0o600))
}

func amazonFR() []testCookie {
	return []testCookie{
		{host: ".amazon.fr", name: "session-id", value: "262-111"},
		{host: ".amazon.fr", name: "i18n-prefs", value: "EUR"},
		{host: ".amazon.fr", name: "at-acbfr", value: "Atza|secret-token"},
		{host: "www.amazon.fr", name: "csm-hit", value: "tb:s-1|2"},
		{host: ".amazon.fr", name: "session-token", value: "tok/+="},
		{host: ".amazon.fr", name: "old", value: "gone", expired: true},
		{host: ".amazon.fr", name: "elsewhere", value: "no", path: "/gp/cart"},
		{host: ".amazon.fr", name: "third", value: "no", partitioned: true},
		{host: ".aws.amazon.com", name: "aws-creds", value: "never"},
		{host: ".amazon.de", name: "session-id", value: "another-store"},
	}
}

// --- accounts connect --------------------------------------------------------------------------------------------------

func TestConnectSendsTheBrowsersSession(t *testing.T) {
	m := newMachine(t)
	m.profile("Default", "Work", amazonFR()...)
	if code := m.run("accounts", "connect", "amazon"); code != 0 {
		t.Fatalf("exit %d: %s", code, m.err)
	}
	if len(m.posts) != 1 {
		t.Fatalf("want one POST /v2/accounts, got %d", len(m.posts))
	}
	body := m.posts[0]
	if body["site"] != "amazon" {
		t.Errorf("site: %v", body["site"])
	}
	if _, named := body["account"]; named {
		t.Errorf("no account is held: none should be named, got %v", body["account"])
	}
	var got []string
	for _, c := range body["cookies"].([]any) {
		c := c.(map[string]any)
		got = append(got, fmt.Sprintf("%s=%s@%s", c["name"], c["value"], c["domain"]))
	}
	want := []string{"session-id=262-111@.amazon.fr", "i18n-prefs=EUR@.amazon.fr", "at-acbfr=Atza|secret-token@.amazon.fr",
		"csm-hit=tb:s-1|2@www.amazon.fr", "session-token=tok/+=@.amazon.fr"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("cookies sent:\n got %v\nwant %v", got, want)
	}
	headers := body["headers"].(map[string]any)
	for name, value := range map[string]string{
		"user-agent":                  "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/159.0.0.0 Safari/537.36",
		"accept-language":             "fr-FR,fr;q=0.9,en-US;q=0.8,en;q=0.7",
		"sec-ch-ua":                   `"Google Chrome";v="159", "Not/A)Brand";v="8", "Chromium";v="159"`,
		"sec-ch-ua-mobile":            "?0",
		"sec-ch-ua-platform":          `"macOS"`,
		"sec-ch-ua-full-version-list": `"Google Chrome";v="159.0.8154.60", "Not/A)Brand";v="8.0.0.0", "Chromium";v="159.0.8154.60"`,
		"sec-ch-ua-platform-version":  `"26.6.2"`,
	} {
		if headers[name] != value {
			t.Errorf("%s:\n got %v\nwant %v", name, headers[name], value)
		}
	}
	// Piped: the account as the API says it, and no secret anywhere in what was written.
	var account map[string]any
	if err := json.Unmarshal(m.out.Bytes(), &account); err != nil || account["id"] != "acc_new" {
		t.Errorf("stdout is not the account: %s", m.out)
	}
	for _, secret := range []string{"secret-token", "262-111", testPassword} {
		if strings.Contains(m.out.String()+m.err.String(), secret) {
			t.Errorf("a secret was written: %s", secret)
		}
	}
	// Nothing of the session is kept on disk: only which account this profile was connected as.
	kept, _ := os.ReadFile(m.app.connectionsPath())
	if !strings.Contains(string(kept), "acc_new") || strings.Contains(string(kept), "secret-token") {
		t.Errorf("accounts.json: %s", kept)
	}
}

func TestConnectForAPersonSaysOneLine(t *testing.T) {
	m := newMachine(t)
	m.profile("Default", "Work", amazonFR()...)
	m.app.OutTTY, m.app.ErrTTY = true, true
	if code := m.run("accounts", "connect", "amazon.fr"); code != 0 {
		t.Fatalf("exit %d: %s", code, m.err)
	}
	if got, want := m.out.String(), "✓ Amazon connected in 0.0 s\n\n  Account   Ada\n  Store     amazon.fr\n  ID        acc_new\n"; got != want {
		t.Errorf("stdout:\n got %q\nwant %q", got, want)
	}
	if !strings.Contains(m.err.String(), "Runs on it: amazon/reviews/list") {
		t.Errorf("stderr: %q", m.err)
	}
}

func TestConnectNamesTheAccountItWasConnectedAs(t *testing.T) {
	m := newMachine(t)
	m.profile("Default", "Work", testCookie{host: ".x.com", name: "auth_token", value: "a"}, testCookie{host: ".x.com", name: "ct0", value: "c"})
	m.held = []map[string]any{{"id": "acc_held", "site": "x", "name": "@ada", "status": "ok"}}
	m.answer = func(body map[string]any, n int) (int, any) {
		if body["account"] == "acc_held" {
			return 422, map[string]any{"error": map[string]any{"code": "invalid_account", "message": "These cookies log in another account."}}
		}
		return 201, map[string]any{"object": "account", "id": "acc_other", "site": "x", "name": "@grace", "status": "ok"}
	}
	if code := m.run("accounts", "connect", "twitter"); code != 0 {
		t.Fatalf("exit %d: %s", code, m.err)
	}
	if len(m.posts) != 2 || m.posts[0]["account"] != "acc_held" {
		t.Fatalf("want the held account named first, then none: %v", m.posts)
	}
	if _, named := m.posts[1]["account"]; named {
		t.Errorf("the second try names no account: %v", m.posts[1])
	}
	// The next time, this profile is known as acc_other: it is named even among several.
	m.held = append(m.held, map[string]any{"id": "acc_other", "site": "x", "name": "@grace", "status": "ok"})
	m.answer = func(body map[string]any, n int) (int, any) {
		return 200, map[string]any{"object": "account", "id": "acc_other", "site": "x", "name": "@grace", "status": "ok"}
	}
	m.posts = nil
	if code := m.run("accounts", "connect", "x"); code != 0 {
		t.Fatalf("exit %d: %s", code, m.err)
	}
	if len(m.posts) != 1 || m.posts[0]["account"] != "acc_other" {
		t.Errorf("want acc_other named: %v", m.posts)
	}
}

func TestConnectSaysWhenNobodyIsSignedIn(t *testing.T) {
	m := newMachine(t)
	m.profile("Default", "Work", testCookie{host: ".x.com", name: "auth_token", value: "a"}) // no ct0: not a session
	code := m.run("accounts", "connect", "x")
	if code != 1 || !strings.Contains(m.err.String(), "No X session in Chrome") || !strings.Contains(m.err.String(), "https://x.com/") {
		t.Errorf("exit %d: %s", code, m.err)
	}
	if len(m.posts) != 0 || len(m.execs) != 0 {
		t.Errorf("nothing should be sent nor asked of the keychain: posts %d, execs %v", len(m.posts), m.execs)
	}
}

func TestConnectAsksWhichWhenSeveral(t *testing.T) {
	m := newMachine(t)
	x := []testCookie{{host: ".x.com", name: "auth_token", value: "a"}, {host: ".x.com", name: "ct0", value: "c"}}
	m.profile("Default", "Work", x...)
	m.profile("Profile 4", "Side", x...)
	code := m.run("accounts", "connect", "x")
	if code != 1 || !strings.Contains(m.err.String(), "Work (Default); Side (Profile 4)") || !strings.Contains(m.err.String(), `--profile "Work"`) {
		t.Errorf("exit %d: %s", code, m.err)
	}
	if len(m.posts) != 0 || len(m.execs) != 0 {
		t.Errorf("nothing should be sent nor asked of the keychain before the choice")
	}
	if code := m.run("accounts", "connect", "x", "--profile", "side"); code != 0 || len(m.posts) != 1 {
		t.Errorf("exit %d, posts %d: %s", code, len(m.posts), m.err)
	}
	// A person at the terminal picks by number.
	m.posts = nil
	m.app.InTTY, m.app.ErrTTY, m.app.In = true, true, strings.NewReader("2\n")
	if code := m.run("accounts", "connect", "x"); code != 0 || len(m.posts) != 1 {
		t.Errorf("exit %d, posts %d: %s", code, len(m.posts), m.err)
	}
}

func TestDryRunReadsNoValueAndSendsNothing(t *testing.T) {
	m := newMachine(t)
	m.profile("Default", "Work", amazonFR()...)
	m.env["LOBSTR_API_KEY"] = "" // works signed out
	if code := m.run("accounts", "connect", "amazon", "--dry-run"); code != 0 {
		t.Fatalf("exit %d: %s", code, m.err)
	}
	for _, name := range m.execs {
		if filepath.Base(name) == "security" {
			t.Errorf("the keychain was asked")
		}
	}
	if len(m.posts) != 0 || strings.Contains(m.out.String(), "secret-token") || !strings.Contains(m.out.String(), "at-acbfr") {
		t.Errorf("posts %d, stdout %s", len(m.posts), m.out)
	}
}

func TestConnectNeedsAKeyBeforeAnythingElse(t *testing.T) {
	m := newMachine(t)
	m.profile("Default", "Work", amazonFR()...)
	m.env["LOBSTR_API_KEY"] = ""
	code := m.run("accounts", "connect", "amazon")
	if code != 1 || !strings.Contains(m.err.String(), "lobstr login") || len(m.execs) != 0 {
		t.Errorf("exit %d, execs %v: %s", code, m.execs, m.err)
	}
}

func TestConnectNeverSendsHalfASession(t *testing.T) {
	m := newMachine(t)
	m.profile("Default", "Work", amazonFR()...)
	m.app.Exec = func(_ context.Context, name string, args ...string) ([]byte, error) {
		if filepath.Base(name) == "security" {
			return []byte("another-password\n"), nil
		}
		return []byte("26.6.2\n"), nil
	}
	code := m.run("accounts", "connect", "amazon")
	if code != 1 || !strings.Contains(m.err.String(), "could not be read") || len(m.posts) != 0 {
		t.Errorf("exit %d, posts %d: %s", code, len(m.posts), m.err)
	}
}

// screens is system_profiler's description of a MacBook Air with a second screen, the built-in one main.
const screens = `{"SPDisplaysDataType":[{"spdisplays_ndrvs":[
  {"_name":"DELL U2720Q","_spdisplays_pixels":"3840 x 2160","_spdisplays_resolution":"1920 x 1080 @ 60.00Hz"},
  {"_name":"Color LCD","_spdisplays_pixels":"2940 x 1912","_spdisplays_resolution":"1470 x 956 @ 60.00Hz","spdisplays_main":"spdisplays_yes"}]}]}`

func TestLinkedInGoesWithItsDevice(t *testing.T) {
	m := newMachine(t)
	m.profile("Default", "Work",
		testCookie{host: ".linkedin.com", name: "bcookie", value: "v=2"},
		testCookie{host: ".www.linkedin.com", name: "li_at", value: "L"},
		testCookie{host: ".www.linkedin.com", name: "JSESSIONID", value: `"ajax:1"`},
		testCookie{host: ".www.linkedin.com", name: "li_a", value: "seat"})
	for _, site := range []string{"linkedin", "salesnav"} {
		m.posts = nil
		if code := m.run("accounts", "connect", site); code != 0 {
			t.Fatalf("%s: exit %d: %s", site, code, m.err)
		}
		body := m.posts[0]
		want := `{"osName":"web","timezoneOffset":2,"timezone":"Asia/Jerusalem","deviceFormFactor":"DESKTOP","displayDensity":2,"displayWidth":2940,"displayHeight":1912}`
		if got := body["headers"].(map[string]any)["x-li-track"]; got != want {
			t.Errorf("%s: x-li-track\n got %v\nwant %s", site, got, want)
		}
		var names []string
		for _, c := range body["cookies"].([]any) {
			names = append(names, c.(map[string]any)["name"].(string))
		}
		if strings.Join(names, ",") != "bcookie,li_at,JSESSIONID,li_a" {
			t.Errorf("%s: every cookie of www.linkedin.com, in the browser's order: %v", site, names)
		}
	}
	if body := m.posts[0]; body["site"] != "sales_navigator" {
		t.Errorf("site: %v", body["site"])
	}
	// On Linux without a screen (a server, an SSH session): said, and nothing sent.
	m.app.OS, m.posts = "linux", nil
	if code := m.run("accounts", "connect", "linkedin"); code != 1 || !strings.Contains(m.err.String(), "no screen here") || len(m.posts) != 0 {
		t.Errorf("exit %d, posts %d: %s", code, len(m.posts), m.err)
	}
}

// fakeChrome stands for Chrome on Linux: it opens the --app page, checks it reads the screen as LinkedIn's script
// does, and sends back what the page would say on a 1920 x 1080 screen at 125 %, in Paris.
func fakeChrome(t *testing.T, said string, opened *[]string) func(string, ...string) (func(), error) {
	return func(path string, args ...string) (func(), error) {
		*opened = append(*opened, path)
		var page string
		for _, a := range args {
			if rest, ok := strings.CutPrefix(a, "--app="); ok {
				page = rest
			}
		}
		if !strings.HasPrefix(page, "http://127.0.0.1:") || !slices.Contains(args, "--no-first-run") ||
			!strings.HasPrefix(args[0], "--user-data-dir=") || strings.Contains(args[0], ".config/google-chrome") {
			t.Errorf("Chrome opened with %v", args)
		}
		go func() {
			r, err := http.Get(page)
			if err != nil {
				t.Error(err)
				return
			}
			html, _ := io.ReadAll(r.Body)
			r.Body.Close()
			for _, line := range []string{"-new Date().getTimezoneOffset() / 60", "new Intl.DateTimeFormat().resolvedOptions().timeZone",
				"d.displayWidth = window.screen.width * window.devicePixelRatio", "d.displayHeight = window.screen.height * window.devicePixelRatio"} {
				if !strings.Contains(string(html), line) {
					t.Errorf("the page lacks LinkedIn's line %q", line)
				}
			}
			if r, err := http.Get(page + "x"); err == nil && r.StatusCode != 404 {
				t.Errorf("another path answered %d", r.StatusCode)
			}
			if _, err := http.Post(page, "text/plain", strings.NewReader(said)); err != nil {
				t.Error(err)
			}
		}()
		return func() {}, nil
	}
}

func TestLinuxAsksChromeForTheScreen(t *testing.T) {
	m := newMachine(t)
	m.app.OS = "linux"
	m.env["DISPLAY"] = ":0"
	m.app.LookPath = func(name string) (string, error) {
		if name == "google-chrome" {
			return "/usr/bin/google-chrome", nil
		}
		return "", fmt.Errorf("no %s here", name)
	}
	var opened []string
	said := `{"timezoneOffset":1,"timezone":"Europe/Paris","displayDensity":1.25,"displayWidth":1920,"displayHeight":1080}`
	m.app.StartChrome = fakeChrome(t, said, &opened)
	track, err := m.app.linkedinDevice()
	want := `{"osName":"web","timezoneOffset":1,"timezone":"Europe/Paris","deviceFormFactor":"DESKTOP","displayDensity":1.25,"displayWidth":1920,"displayHeight":1080}`
	if err != nil || track != want || len(opened) != 1 || opened[0] != "/usr/bin/google-chrome" {
		t.Errorf("err %v, opened %v\n got %s\nwant %s", err, opened, track, want)
	}
	// Each value as the page wrote it: a screen whose product is not whole stays as JavaScript wrote it.
	odd := `{"timezoneOffset":5.5,"timezone":"Asia/Kolkata","displayDensity":1.100000023841858,"displayWidth":1689.6000366210938,"displayHeight":950.4000205993652}`
	m.app.StartChrome = fakeChrome(t, odd, &opened)
	if track, err := m.app.linkedinDevice(); err != nil || !strings.Contains(track, `"timezoneOffset":5.5,"timezone":"Asia/Kolkata","deviceFormFactor":"DESKTOP","displayDensity":1.100000023841858,"displayWidth":1689.6000366210938`) {
		t.Errorf("err %v, got %s", err, track)
	}
	// A page that says less is not taken.
	m.app.StartChrome = fakeChrome(t, `{"timezoneOffset":1,"timezone":"Europe/Paris","displayDensity":0}`, &opened)
	if _, err := m.app.linkedinDevice(); err == nil {
		t.Errorf("a screen of nothing was taken")
	}
	// Neither macOS nor Linux.
	m.app.OS = "windows"
	if _, err := m.app.linkedinDevice(); err == nil || !strings.Contains(err.Error(), "macOS and Linux") {
		t.Errorf("err %v", err)
	}
}

func TestMainScreen(t *testing.T) {
	w, h, d, ok := mainScreen([]byte(screens))
	if !ok || w != 2940 || h != 1912 || d != 2 {
		t.Errorf("got %d %d %v %v", w, h, d, ok)
	}
	one := `{"SPDisplaysDataType":[{"spdisplays_ndrvs":[{"_spdisplays_pixels":"1920 x 1080","_spdisplays_resolution":"1280 x 720 @ 60.00Hz"}]}]}`
	if w, h, d, ok := mainScreen([]byte(one)); !ok || w != 1920 || h != 1080 || d != 1.5 {
		t.Errorf("got %d %d %v %v", w, h, d, ok)
	}
	if _, _, _, ok := mainScreen([]byte(`{"SPDisplaysDataType":[]}`)); ok {
		t.Errorf("no screen, no device")
	}
}

func TestAccountsListAndRemove(t *testing.T) {
	m := newMachine(t)
	last := "2026-12-18T10:00:00Z"
	m.held = []map[string]any{{"id": "acc_1", "site": "x", "name": "@ada", "status": "ok", "country": "US", "last_used_at": last}}
	m.app.OutTTY = true
	if code := m.run("accounts"); code != 0 || !strings.Contains(m.out.String(), "acc_1  x     @ada  ok      US       2 h ago") {
		t.Errorf("exit %d: %q %s", code, m.out, m.err)
	}
	m.app.OutTTY = false
	if code := m.run("accounts", "--json"); code != 0 || !strings.HasPrefix(m.out.String(), `[{"`) {
		t.Errorf("exit %d: %s", code, m.out)
	}
	if code := m.run("accounts", "rm", "acc_1"); code != 0 || len(m.deletes) != 1 || m.deletes[0] != "acc_1" {
		t.Errorf("exit %d, deletes %v", code, m.deletes)
	}
}

// --- the small parts ---------------------------------------------------------------------------------------------------

func TestBrandListIsChromes(t *testing.T) {
	// Chrome's own lists, as sent by those versions.
	for version, want := range map[string]string{
		"110.0.5481.77":  `"Chromium";v="110", "Not A(Brand";v="24", "Google Chrome";v="110"`,
		"115.0.5790.110": `"Not/A)Brand";v="99", "Google Chrome";v="115", "Chromium";v="115"`,
		"131.0.6778.86":  `"Google Chrome";v="131", "Chromium";v="131", "Not_A Brand";v="24"`,
		"159.0.8154.60":  `"Google Chrome";v="159", "Not/A)Brand";v="8", "Chromium";v="159"`,
	} {
		if got := brandList(version, false); got != want {
			t.Errorf("%s:\n got %s\nwant %s", version, got, want)
		}
	}
	if got, want := brandList("159.0.8154.60", true), `"Google Chrome";v="159.0.8154.60", "Not/A)Brand";v="8.0.0.0", "Chromium";v="159.0.8154.60"`; got != want {
		t.Errorf("full list:\n got %s\nwant %s", got, want)
	}
}

func TestAcceptLanguage(t *testing.T) {
	for given, want := range map[string]string{
		"fr-FR,fr,en-US,en": "fr-FR,fr;q=0.9,en-US;q=0.8,en;q=0.7",
		"en-US,en":          "en-US,en;q=0.9",
		"en-US":             "en-US",
		"":                  "",
	} {
		if got := acceptLanguage(given); got != want {
			t.Errorf("%q: got %q, want %q", given, got, want)
		}
	}
}

func TestResolveSite(t *testing.T) {
	for typed, want := range map[string][2]string{
		"amazon": {"amazon", ""}, "Amazon.fr": {"amazon", "amazon.fr"}, "https://www.amazon.co.uk/dp/B0": {"amazon", "amazon.co.uk"},
		"x": {"x", ""}, "twitter": {"x", ""}, "twitter.com": {"x", ""}, "fb": {"facebook", ""}, "leboncoin.fr": {"leboncoin", ""},
		"https://www.linkedin.com/sales/home": {"sales_navigator", ""}, "linkedin.com": {"linkedin", ""}, "salesnav": {"sales_navigator", ""},
		"instagram": {"instagram", ""}, "ig": {"instagram", ""}, "https://www.instagram.com/nasa/": {"instagram", ""},
	} {
		site, target, ok := resolveSite(typed)
		if !ok || site.ID != want[0] || target != want[1] {
			t.Errorf("%q: got %q %q %v, want %v", typed, site.ID, target, ok, want)
		}
	}
	if _, _, ok := resolveSite("tiktok"); ok {
		t.Errorf("tiktok is not a site accounts connect to")
	}
}

func TestHostKeys(t *testing.T) {
	if got, want := hostKeys("www.amazon.co.uk"), []string{"www.amazon.co.uk", ".www.amazon.co.uk", ".amazon.co.uk", ".co.uk"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if got, want := hostKeys("x.com"), []string{"x.com", ".x.com"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestParseOptions(t *testing.T) {
	got, err := parseOptions([]string{`query=bakeries in Austin, TX`, "near.lat=30.27", "near.lng=-97.74", "open=true", `tags=["a","b"]`, "zip=01234", "id=12345678901234567890"})
	must(t, err)
	raw, _ := json.Marshal(got)
	want := `{"id":12345678901234567890,"near":{"lat":30.27,"lng":-97.74},"open":true,"query":"bakeries in Austin, TX","tags":["a","b"],"zip":"01234"}`
	if string(raw) != want {
		t.Errorf("\n got %s\nwant %s", raw, want)
	}
	for _, bad := range [][]string{{"query"}, {"=x"}, {"a..b=1"}, {"a=1", "a.b=2"}} {
		if _, err := parseOptions(bad); err == nil {
			t.Errorf("%v should be refused", bad)
		}
	}
}

func TestGroup(t *testing.T) {
	for n, want := range map[float64]string{0: "0", 1: "1", 1234: "1,234", 1234567.5: "1,234,567.5", 0.25: "0.25"} {
		if got := group(n); got != want {
			t.Errorf("%v: got %s, want %s", n, got, want)
		}
	}
}

func TestLinuxStoreOpensWithChromesFixedKey(t *testing.T) {
	// On Linux without a keyring Chrome encrypts under a fixed password, one round; newer builds keep the store
	// in Network/.
	m := newMachine(t)
	m.app.OS = "linux"
	m.profile("Default", "Work", testCookie{host: ".x.com", name: "auth_token", value: "a"}, testCookie{host: ".x.com", name: "ct0", value: "c"})
	root := filepath.Join(m.chrome, "Default")
	must(t, os.MkdirAll(filepath.Join(root, "Network"), 0o700))
	must(t, os.Rename(filepath.Join(root, "Cookies"), filepath.Join(root, "Network", "Cookies")))
	db, err := sql.Open("sqlite", filepath.Join(root, "Network", "Cookies"))
	must(t, err)
	for _, name := range []string{"auth_token", "ct0"} {
		digest := sha256.Sum256([]byte(".x.com"))
		plain := append(digest[:], []byte("linux-"+name)...)
		pad := aes.BlockSize - len(plain)%aes.BlockSize
		plain = append(plain, bytes.Repeat([]byte{byte(pad)}, pad)...)
		block, err := aes.NewCipher(deriveKey([]byte("peanuts"), 1))
		must(t, err)
		enc := make([]byte, len(plain))
		cipher.NewCBCEncrypter(block, bytes.Repeat([]byte(" "), aes.BlockSize)).CryptBlocks(enc, plain)
		_, err = db.Exec("UPDATE cookies SET encrypted_value = ? WHERE name = ?", append([]byte("v10"), enc...), name)
		must(t, err)
	}
	must(t, db.Close())
	if code := m.run("accounts", "connect", "x"); code != 0 {
		t.Fatalf("exit %d: %s", code, m.err)
	}
	cookies := m.posts[0]["cookies"].([]any)
	first := cookies[0].(map[string]any)
	headers := m.posts[0]["headers"].(map[string]any)
	if len(cookies) != 2 || first["value"] != "linux-auth_token" || headers["sec-ch-ua-platform"] != `"Linux"` ||
		!strings.Contains(headers["user-agent"].(string), "X11; Linux x86_64") {
		t.Errorf("cookies %v, headers %v", cookies, headers)
	}
	if headers["sec-ch-ua-platform-version"] != `""` {
		t.Errorf("Chrome on Linux says its system's version empty: got %v", headers["sec-ch-ua-platform-version"])
	}
	for _, name := range m.execs {
		if filepath.Base(name) == "security" {
			t.Errorf("the macOS keychain was asked on Linux")
		}
	}
}

func TestLinuxLanguagesWhenTheProfileSetsNone(t *testing.T) {
	m := newMachine(t)
	m.app.OS = "linux"
	for env, want := range map[string]string{"": "en-US,en", "C.UTF-8": "en-US,en", "en_US.UTF-8": "en-US,en", "fr_FR.UTF-8": ""} {
		m.env["LANG"] = env
		if got := m.app.linuxLanguages(); got != want {
			t.Errorf("LANG=%q: got %q, want %q", env, got, want)
		}
	}
	m.env["LANG"], m.env["LANGUAGE"] = "fr_FR.UTF-8", "en_US:fr"
	if got := m.app.linuxLanguages(); got != "en-US,en" {
		t.Errorf("LANGUAGE comes first: got %q", got)
	}
}
