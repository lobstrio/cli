package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/sha1"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

// How Chrome keeps its cookies (components/os_crypt and net/extras/sqlite in Chromium's source; the same reading as
// yt-dlp's --cookies-from-browser):
//
//   - one SQLite file per profile, `Cookies` (in `Network/` on Windows and newer Linux builds); names, hosts and
//     paths in the clear, values encrypted in `encrypted_value`;
//   - a value starts with a version: `v10` is AES-128-CBC (IV: 16 spaces) under a key derived with PBKDF2-SHA1 and
//     the salt "saltysalt" from a password: on macOS the one in the login keychain ("Chrome Safe Storage", 1003
//     rounds), on Linux "peanuts" (1 round), or for `v11` the one in the desktop's keyring;
//   - since the store's version 24 the clear value starts with the SHA-256 of the cookie's host: it also says the
//     key was the right one.
//
// Nothing here writes: the store is opened read-only, and no value is ever printed or kept on disk.

// Browser is a Chromium browser on this machine.
type Browser struct {
	ID      string // chrome
	Title   string // Chrome
	Root    string // its user data directory
	Keyring string // the name its key is kept under: "Chrome" for "Chrome Safe Storage"
}

// Profile is one of a browser's profiles.
type Profile struct {
	Browser Browser
	Dir     string // Default, Profile 4
	Name    string // as Chrome shows it: "Work"
	Email   string // the Google account signed in to the profile, when there is one
}

// Label names a profile for a person: Work (Profile 4).
func (p Profile) Label() string {
	if p.Name == "" || p.Name == p.Dir {
		return p.Dir
	}
	return fmt.Sprintf("%s (%s)", p.Name, p.Dir)
}

func (p Profile) cookiesPath() string {
	for _, rel := range []string{filepath.Join("Network", "Cookies"), "Cookies"} {
		path := filepath.Join(p.Browser.Root, p.Dir, rel)
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	return ""
}

// chrome finds Google Chrome's user data directory.
func (app *App) chrome() (Browser, error) {
	b := Browser{ID: "chrome", Title: "Chrome", Keyring: "Chrome"}
	if dir := app.Env("LOBSTR_CHROME_DIR"); dir != "" {
		b.Root = dir
	} else {
		switch app.OS {
		case "darwin":
			b.Root = filepath.Join(app.Home, "Library", "Application Support", "Google", "Chrome")
		case "linux":
			config := app.Env("XDG_CONFIG_HOME")
			if config == "" {
				config = filepath.Join(app.Home, ".config")
			}
			b.Root = filepath.Join(config, "google-chrome")
		default:
			return b, fail("unsupported_system", "Reading a session from Chrome is there on macOS and Linux only for now: on Windows, Chrome ties its cookies to itself.",
				"Connect the account with the lobstr.io extension or the API: https://docs.lobstr.io/accounts")
		}
	}
	if _, err := os.Stat(b.Root); err != nil {
		return b, fail("browser_not_found", "Google Chrome was not found on this machine (no "+b.Root+").",
			"Sign in to the site in Chrome, then run this again. Other ways to connect an account: https://docs.lobstr.io/accounts")
	}
	return b, nil
}

// profiles lists a browser's profiles that hold cookies, the one used last first.
func (b Browser) profiles() []Profile {
	var state struct {
		Profile struct {
			InfoCache map[string]struct {
				Name     string `json:"name"`
				UserName string `json:"user_name"`
			} `json:"info_cache"`
			LastUsed string `json:"last_used"`
		} `json:"profile"`
	}
	if raw, err := os.ReadFile(filepath.Join(b.Root, "Local State")); err == nil {
		_ = json.Unmarshal(raw, &state)
	}
	seen := map[string]bool{}
	var out []Profile
	add := func(dir string) {
		if seen[dir] {
			return
		}
		p := Profile{Browser: b, Dir: dir}
		if p.cookiesPath() == "" {
			return
		}
		seen[dir] = true
		if info, ok := state.Profile.InfoCache[dir]; ok {
			p.Name, p.Email = info.Name, info.UserName
		}
		out = append(out, p)
	}
	for dir := range state.Profile.InfoCache {
		add(dir)
	}
	// A browser whose Local State lists nothing still has its folders.
	if entries, err := os.ReadDir(b.Root); err == nil {
		for _, e := range entries {
			if e.IsDir() && (e.Name() == "Default" || strings.HasPrefix(e.Name(), "Profile ")) {
				add(e.Name())
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, c := out[i], out[j]
		if (a.Dir == state.Profile.LastUsed) != (c.Dir == state.Profile.LastUsed) {
			return a.Dir == state.Profile.LastUsed
		}
		if (a.Dir == "Default") != (c.Dir == "Default") {
			return a.Dir == "Default"
		}
		return a.Dir < c.Dir
	})
	return out
}

// storedCookie is a cookie as the store holds it: its value still encrypted.
type storedCookie struct {
	Host    string
	Name    string
	Path    string
	Plain   string
	Enc     []byte
	Created int64
}

// jar is what a profile's store holds for some hosts.
type jar struct {
	Meta    int // the store's version
	Cookies []storedCookie
}

// chromeTime is a moment as Chrome writes it: microseconds since 1601-01-01 UTC.
func chromeTime(t time.Time) int64 {
	return (t.Unix()+11644473600)*1_000_000 + int64(t.Nanosecond()/1000)
}

// readJar reads, without decrypting anything, the cookies a profile's browser would send to `hosts` at their
// root: unexpired, not partitioned to another site, in the order Chrome sends them (longest path first, then
// oldest first).
func readJar(path string, hosts []string, now time.Time) (*jar, error) {
	db, cleanup, err := openStore(path)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	out := &jar{}
	var version string
	if err := db.QueryRow("SELECT value FROM meta WHERE key = 'version'").Scan(&version); err == nil {
		fmt.Sscanf(version, "%d", &out.Meta)
	}
	columns := map[string]bool{}
	rows, err := db.Query("PRAGMA table_info(cookies)")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var cid int
		var name, kind string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &kind, &notnull, &dflt, &pk); err == nil {
			columns[name] = true
		}
	}
	rows.Close()
	if !columns["encrypted_value"] || !columns["host_key"] {
		return nil, errors.New("this is not a Chrome cookie store we read")
	}
	partition, expires := "''", "1"
	if columns["top_frame_site_key"] {
		partition = "top_frame_site_key"
	}
	if columns["has_expires"] {
		expires = "has_expires"
	}
	var keys []any
	for _, host := range hosts {
		for _, key := range hostKeys(host) {
			keys = append(keys, key)
		}
	}
	query := fmt.Sprintf(`SELECT host_key, name, path, value, encrypted_value, creation_utc, expires_utc, %s, %s
		FROM cookies WHERE host_key IN (%s)`, expires, partition, strings.TrimSuffix(strings.Repeat("?,", len(keys)), ","))
	found, err := db.Query(query, keys...)
	if err != nil {
		return nil, err
	}
	defer found.Close()
	limit := chromeTime(now)
	for found.Next() {
		var c storedCookie
		var expiresAt int64
		var hasExpires int
		var partitionKey string
		var plain []byte
		if err := found.Scan(&c.Host, &c.Name, &c.Path, &plain, &c.Enc, &c.Created, &expiresAt, &hasExpires, &partitionKey); err != nil {
			return nil, err
		}
		c.Plain = string(plain)
		if partitionKey != "" || c.Path != "/" || (hasExpires != 0 && expiresAt != 0 && expiresAt <= limit) {
			continue
		}
		out.Cookies = append(out.Cookies, c)
	}
	if err := found.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(out.Cookies, func(i, j int) bool {
		a, b := out.Cookies[i], out.Cookies[j]
		if len(a.Path) != len(b.Path) {
			return len(a.Path) > len(b.Path)
		}
		return a.Created < b.Created
	})
	return out, nil
}

// has says whether every one of `names` is among the jar's cookies.
func (j *jar) has(names []string) bool {
	for _, name := range names {
		found := false
		for _, c := range j.Cookies {
			if c.Name == name {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// openStore opens a cookie store read-only as it stands on disk, whatever lock the running browser holds
// (immutable: SQLite reads the file and nothing else). Where that fails, a private copy is read and removed.
func openStore(path string) (*sql.DB, func(), error) {
	uri := (&url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: "mode=ro&immutable=1"}).String()
	db, err := sql.Open("sqlite", uri)
	if err == nil {
		if err = db.Ping(); err == nil {
			var n int
			if err = db.QueryRow("SELECT count(*) FROM sqlite_master").Scan(&n); err == nil {
				return db, func() { db.Close() }, nil
			}
		}
		db.Close()
	}
	dir, err := os.MkdirTemp("", "lobstr-")
	if err != nil {
		return nil, nil, err
	}
	remove := func() { os.RemoveAll(dir) }
	copyPath := filepath.Join(dir, "store")
	if err := copyFile(path, copyPath); err != nil {
		remove()
		return nil, nil, err
	}
	db, err = sql.Open("sqlite", (&url.URL{Scheme: "file", Path: filepath.ToSlash(copyPath), RawQuery: "mode=ro"}).String())
	if err != nil {
		remove()
		return nil, nil, err
	}
	return db, func() { db.Close(); remove() }, nil
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// --- keys -----------------------------------------------------------------------------------------------------------

// storeKeys are the keys a browser's cookie values are encrypted under, by the version each value names.
type storeKeys map[string][][]byte

func deriveKey(password []byte, rounds int) []byte {
	key, _ := pbkdf2.Key(sha1.New, string(password), []byte("saltysalt"), rounds, 16)
	return key
}

// keys gets the keys of a browser's cookie store. On macOS the password is in the login keychain: the system asks
// the person once (their Mac password), and "Always Allow" makes every next time silent.
func (app *App) keys(b Browser) (storeKeys, error) {
	switch app.OS {
	case "darwin":
		password, err := app.macPassword(b)
		if err != nil {
			return nil, err
		}
		return storeKeys{"v10": {deriveKey(password, 1003)}}, nil
	case "linux":
		// `v10` values are under Chrome's fixed password; `v11` values under the keyring's, when there is one to
		// ask. Chrome has written both kinds under an empty password too: it is tried last, as Chrome does.
		keys := storeKeys{"v10": {deriveKey([]byte("peanuts"), 1), deriveKey(nil, 1)}, "v11": {deriveKey(nil, 1)}}
		if password := app.linuxPassword(b); password != nil {
			keys["v11"] = [][]byte{deriveKey(password, 1), deriveKey(nil, 1)}
		}
		return keys, nil
	}
	return nil, fail("unsupported_system", "Reading a session from Chrome is there on macOS and Linux only for now.", "")
}

// keychainPrompt is how long the keychain may take to answer by itself: longer, the system's window is on screen
// and a person is answering it.
const keychainPrompt = 700 * time.Millisecond

func (app *App) macPassword(b Browser) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	// The call answers at once when access was allowed before. When it does not, the system's window is on screen:
	// say what it is for.
	done := make(chan struct{})
	go func() {
		select {
		case <-done:
		case <-time.After(keychainPrompt):
			app.note("%s", app.dim(`macOS asks for your Mac password: it lets lobstr read `+b.Title+`'s cookies. "Always Allow" makes the next time instant.`))
		}
	}()
	out, err := app.Exec(ctx, "/usr/bin/security", "find-generic-password", "-w", "-a", b.Keyring, "-s", b.Keyring+" Safe Storage")
	close(done)
	password := bytes.TrimRight(out, "\n")
	if err != nil || len(password) == 0 {
		return nil, fail("key_unavailable", "macOS did not give "+b.Title+"'s key: the request was denied, or this session has no access to the keychain (over SSH, for instance).",
			`Run it again in a terminal on the Mac itself and choose "Always Allow".`)
	}
	return password, nil
}

// linuxPassword asks the desktop's keyring (GNOME's, through secret-tool) for the browser's password; nil when
// there is none to ask, and the store's `v10` values then hold everything.
func (app *App) linuxPassword(b Browser) []byte {
	if _, err := app.LookPath("secret-tool"); err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := app.Exec(ctx, "secret-tool", "lookup", "application", strings.ToLower(b.Keyring))
	if err != nil || len(bytes.TrimSpace(out)) == 0 {
		return nil
	}
	return bytes.TrimRight(out, "\n")
}

var errWrongKey = errors.New("the key does not open this value")

// open decrypts one stored cookie's value.
func (keys storeKeys) open(c storedCookie, meta int) (string, error) {
	if len(c.Enc) == 0 {
		return c.Plain, nil
	}
	if len(c.Enc) < 3 {
		return "", errWrongKey
	}
	version := string(c.Enc[:3])
	candidates, known := keys[version]
	if !known {
		if version == "v10" || version == "v11" || version == "v20" {
			return "", fmt.Errorf("values written as %s cannot be read here", version)
		}
		return string(c.Enc), nil // older than the versions: kept in the clear
	}
	for _, key := range candidates {
		if value, err := decryptCBC(c.Enc[3:], key, c.Host, meta); err == nil {
			return value, nil
		}
	}
	return "", errWrongKey
}

func decryptCBC(ciphertext, key []byte, host string, meta int) (string, error) {
	if len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		return "", errWrongKey
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	plain := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, bytes.Repeat([]byte(" "), aes.BlockSize)).CryptBlocks(plain, ciphertext)
	pad := int(plain[len(plain)-1])
	if pad < 1 || pad > aes.BlockSize || pad > len(plain) {
		return "", errWrongKey
	}
	for _, b := range plain[len(plain)-pad:] {
		if int(b) != pad {
			return "", errWrongKey
		}
	}
	plain = plain[:len(plain)-pad]
	if meta >= 24 {
		digest := sha256.Sum256([]byte(host))
		if len(plain) < len(digest) || !bytes.Equal(plain[:len(digest)], digest[:]) {
			return "", errWrongKey
		}
		plain = plain[len(digest):]
	}
	if !utf8.Valid(plain) {
		return "", errWrongKey
	}
	return string(plain), nil
}
