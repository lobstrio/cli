package main

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// add puts cookies in a profile's store, as Chrome does when the person signs in.
func (m *machine) add(dir string, cookies ...testCookie) {
	t := m.t
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(m.chrome, dir, "Cookies"))
	must(t, err)
	defer db.Close()
	now := chromeTime(m.app.Now())
	for i, c := range cookies {
		_, err := db.Exec(`DELETE FROM cookies WHERE host_key = ? AND name = ?`, c.host, c.name)
		must(t, err)
		_, err = db.Exec(`INSERT INTO cookies VALUES(?,?,'',?,'',?,'/',?,1,1,?,1,1,1,0,2,443,?,0,0)`,
			now+int64(i), c.host, c.name, encrypt(t, testPassword, c.host, c.value), now+86400*1_000_000, now, now)
		must(t, err)
	}
}

func pinterest(auth string) []testCookie {
	return []testCookie{
		{host: ".pinterest.com", name: "_pinterest_sess", value: "sess-" + auth},
		{host: "www.pinterest.com", name: "csrftoken", value: "csrf"},
		{host: ".pinterest.com", name: "_auth", value: auth},
	}
}

func TestPinterestVisitorIsNotSignedIn(t *testing.T) {
	m := newMachine(t)
	m.profile("Default", "Work", pinterest("0")...)
	if code := m.run("accounts", "connect", "pinterest"); code != 1 || !strings.Contains(m.err.String(), "No Pinterest session in Chrome") || len(m.posts) != 0 {
		t.Errorf("a visitor's cookies: exit %d, posts %d: %s", code, len(m.posts), m.err)
	}
	m.add("Default", pinterest("1")...)
	if code := m.run("accounts", "connect", "pinterest"); code != 0 || len(m.posts) != 1 {
		t.Errorf("a member's cookies: exit %d, posts %d: %s", code, len(m.posts), m.err)
	}
}

func TestNotSignedInOpensTheSiteAndWaits(t *testing.T) {
	m := newMachine(t)
	m.profile("Default", "Work", pinterest("0")...)
	m.profile("Profile 4", "Side", testCookie{host: ".example.com", name: "x", value: "y"})
	m.app.InTTY, m.app.ErrTTY = true, true
	opened, looks := "", 0
	m.app.OpenInChrome = func(b Browser, p Profile, url string) error {
		opened = p.Dir + " " + url
		return nil
	}
	sleep := m.app.Sleep
	m.app.Sleep = func(d time.Duration) {
		looks++
		if looks == 3 { // the person signed in, and Chrome wrote it
			m.add("Default", pinterest("1")...)
		}
		sleep(d)
	}
	if code := m.run("accounts", "connect", "pinterest"); code != 0 {
		t.Fatalf("exit %d: %s", code, m.err)
	}
	if opened != "Default https://www.pinterest.com/login/" || looks != 3 || len(m.posts) != 1 {
		t.Errorf("opened %q, looks %d, posts %d", opened, looks, len(m.posts))
	}
	for _, said := range []string{"Sign in to Pinterest in the Chrome window that opened (profile Work (Default))", "✓ Signed in to Pinterest."} {
		if !strings.Contains(m.err.String(), said) {
			t.Errorf("missing %q in: %s", said, m.err)
		}
	}
	cookies := m.posts[0]["cookies"].([]any)
	if first := cookies[0].(map[string]any); first["value"] != "sess-1" {
		t.Errorf("the new session goes: %v", cookies)
	}
}

func TestRefusedSessionIsSignedInAgain(t *testing.T) {
	m := newMachine(t)
	m.profile("Default", "Work", testCookie{host: ".x.com", name: "auth_token", value: "old"}, testCookie{host: ".x.com", name: "ct0", value: "c"})
	m.app.InTTY, m.app.ErrTTY = true, true
	m.app.OpenInChrome = func(Browser, Profile, string) error { return nil }
	m.answer = func(body map[string]any, n int) (int, any) {
		if n == 1 {
			return 422, map[string]any{"error": map[string]any{"code": "invalid_cookies", "message": "These cookies do not hold a login: X shows no one logged in."}}
		}
		return 201, map[string]any{"object": "account", "id": "acc_x", "site": "x", "name": "@ada", "status": "ok"}
	}
	looks := 0
	m.app.Sleep = func(time.Duration) {
		looks++
		if looks == 2 {
			m.add("Default", testCookie{host: ".x.com", name: "auth_token", value: "new"})
		}
	}
	if code := m.run("accounts", "connect", "x"); code != 0 {
		t.Fatalf("exit %d: %s", code, m.err)
	}
	if len(m.posts) != 2 || !strings.Contains(m.err.String(), "X says this session is signed out.") {
		t.Fatalf("posts %d: %s", len(m.posts), m.err)
	}
	for _, c := range m.posts[1]["cookies"].([]any) {
		if c := c.(map[string]any); c["name"] == "auth_token" && c["value"] != "new" {
			t.Errorf("the second try sends the new login: %v", c)
		}
	}
}

func TestAgentWaitsWhenItSaysSo(t *testing.T) {
	m := newMachine(t)
	m.profile("Default", "Work", testCookie{host: ".example.com", name: "x", value: "y"})
	m.app.OpenInChrome = func(Browser, Profile, string) error { return nil }
	looks := 0
	m.app.Sleep = func(time.Duration) {
		if looks++; looks == 1 {
			m.add("Default", testCookie{host: ".x.com", name: "auth_token", value: "a"}, testCookie{host: ".x.com", name: "ct0", value: "c"})
		}
	}
	// Without --wait, an agent is told at once.
	if code := m.run("accounts", "connect", "x", "--json"); code != 1 || !strings.Contains(m.err.String(), "--wait") {
		t.Errorf("exit %d: %s", code, m.err)
	}
	if code := m.run("accounts", "connect", "x", "--json", "--wait"); code != 0 {
		t.Fatalf("exit %d: %s", code, m.err)
	}
	var waiting map[string]any
	must(t, json.Unmarshal([]byte(strings.SplitN(m.err.String(), "\n", 2)[0]), &waiting))
	if waiting["object"] != "sign_in" || waiting["status"] != "waiting" || waiting["url"] != "https://x.com/login" {
		t.Errorf("the agent is told where to sign in: %v", waiting)
	}
}

func TestSignInWaitEnds(t *testing.T) {
	m := newMachine(t)
	m.profile("Default", "Work", testCookie{host: ".example.com", name: "x", value: "y"})
	m.app.OpenInChrome = func(Browser, Profile, string) error { return nil }
	if code := m.run("accounts", "connect", "x", "--wait"); code != 1 || !strings.Contains(m.err.String(), "No sign-in to X came within 10 minutes") {
		t.Errorf("exit %d: %s", code, m.err)
	}
}
