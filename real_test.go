package main

import (
	"encoding/json"
	"os"
	"testing"
)

// TestRealChromeStore opens this machine's own Chrome store, the real one, and decrypts every cookie the browser
// sends a host: the check no made-up profile can give. Off unless asked, as on macOS it makes the system ask for
// the person's password:
//
//	LOBSTR_TEST_REAL_CHROME=x.com go test -run TestRealChromeStore -v
//
// It says how many cookies each profile holds for the host and under which version they are kept; never a value.
func TestRealChromeStore(t *testing.T) {
	host := os.Getenv("LOBSTR_TEST_REAL_CHROME")
	if host == "" {
		t.Skip("set LOBSTR_TEST_REAL_CHROME to a host, as x.com")
	}
	app := newApp()
	browser, err := app.chrome()
	must(t, err)
	profiles := browser.profiles()
	if len(profiles) == 0 {
		t.Fatal("no Chrome profile with cookies on this machine")
	}
	keys, err := app.keys(browser)
	must(t, err)
	total := 0
	for _, p := range profiles {
		j, err := readJar(p.cookiesPath(), []string{host}, app.Now())
		must(t, err)
		versions := map[string]int{}
		for _, c := range j.Cookies {
			version := "clear"
			if len(c.Enc) >= 3 {
				version = string(c.Enc[:3])
			}
			versions[version]++
			value, err := keys.open(c, j.Meta)
			if want := os.Getenv("LOBSTR_TEST_REAL_VALUE"); want != "" && c.Name == "lobstr_probe" {
				if value != want {
					t.Errorf("%s: lobstr_probe opened as %d bytes, not the %d the site set", p.Dir, len(value), len(want))
				} else {
					t.Logf("%s: lobstr_probe opened to the very value the site set", p.Dir)
				}
			}
			if err != nil {
				t.Errorf("%s: cookie %q of %s (%s, store version %d) did not open: %v", p.Dir, c.Name, c.Host, version, j.Meta, err)
			} else if value == "" {
				t.Logf("%s: cookie %q of %s is empty", p.Dir, c.Name, c.Host)
			}
		}
		total += len(j.Cookies)
		t.Logf("%s: %d cookies for %s opened, store version %d, kept as %v", p.Dir, len(j.Cookies), host, j.Meta, versions)
	}
	if total == 0 {
		t.Errorf("no cookie for %s in any profile: open the site in Chrome first", host)
	}
	if identity, err := app.identity(profiles[0]); err != nil {
		t.Errorf("identity: %v", err)
	} else {
		raw, _ := json.Marshal(identity)
		t.Logf("identity: %s", raw)
	}
}
