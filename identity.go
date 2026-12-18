package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// The browser's identity: the headers Chrome says to a site, which POST /v2/accounts takes in `headers` so the
// account's calls say the browser its session was given to. The lobstr.io extension reads them from the browser
// itself (navigator); here they are worked out from the same browser's own files, the way Chrome works them out
// (components/embedder_support/user_agent_utils.cc), and nothing else:
//
//   - the user agent is the reduced one, fixed but for the major version and the system;
//   - `sec-ch-ua` lists three brands, one a decoy, whose spelling and order follow the major version;
//   - `accept-language` is the profile's languages, the first at full weight, each next one 0.1 less.
//
// Checked against a capture of Chrome 159 on macOS (17/12/2026), header for header.

// brandList writes Chrome's brand list for a version: `full` false gives sec-ch-ua (major versions), true gives
// sec-ch-ua-full-version-list.
func brandList(version string, full bool) string {
	major, _ := strconv.Atoi(strings.SplitN(version, ".", 2)[0])
	chars := []string{" ", "(", ":", "-", ".", "/", ")", ";", "=", "?", "_"}
	decoyVersions := []string{"8", "99", "24"}
	decoy := "Not" + chars[major%len(chars)] + "A" + chars[(major+1)%len(chars)] + "Brand"
	decoyVersion, ours := decoyVersions[major%len(decoyVersions)], strconv.Itoa(major)
	if full {
		decoyVersion, ours = decoyVersion+".0.0.0", version
	}
	entries := [3][2]string{{decoy, decoyVersion}, {"Chromium", ours}, {"Google Chrome", ours}}
	orders := [6][3]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}}
	order := orders[major%len(orders)]
	var placed [3][2]string
	for i, entry := range entries {
		placed[order[i]] = entry
	}
	parts := make([]string, 0, 3)
	for _, entry := range placed {
		parts = append(parts, fmt.Sprintf(`"%s";v="%s"`, entry[0], entry[1]))
	}
	return strings.Join(parts, ", ")
}

// acceptLanguage writes Chrome's Accept-Language from a profile's languages ("fr-FR,fr,en-US,en").
func acceptLanguage(languages string) string {
	seen := map[string]bool{}
	var parts []string
	for _, l := range strings.Split(languages, ",") {
		l = strings.TrimSpace(l)
		if l == "" || seen[l] || len(parts) == 10 {
			continue
		}
		seen[l] = true
		if len(parts) == 0 {
			parts = append(parts, l)
		} else {
			parts = append(parts, fmt.Sprintf("%s;q=%.1f", l, 1-float64(len(parts))/10))
		}
	}
	return strings.Join(parts, ",")
}

// identity gives the headers a profile's Chrome says to a site.
func (app *App) identity(p Profile) (map[string]string, error) {
	raw, err := os.ReadFile(filepath.Join(p.Browser.Root, "Last Version"))
	version := strings.TrimSpace(string(raw))
	if err != nil || strings.Count(version, ".") != 3 {
		return nil, fail("browser_version_unknown", "Could not read which version of "+p.Browser.Title+" this is.",
			"Open "+p.Browser.Title+" once, then run this again.")
	}
	major := strings.SplitN(version, ".", 2)[0]
	var system, platform string
	switch app.OS {
	case "darwin":
		system, platform = "Macintosh; Intel Mac OS X 10_15_7", "macOS"
	case "linux":
		system, platform = "X11; Linux x86_64", "Linux"
	default:
		system, platform = "Windows NT 10.0; Win64; x64", "Windows"
	}
	headers := map[string]string{
		"user-agent":                  "Mozilla/5.0 (" + system + ") AppleWebKit/537.36 (KHTML, like Gecko) Chrome/" + major + ".0.0.0 Safari/537.36",
		"sec-ch-ua":                   brandList(version, false),
		"sec-ch-ua-mobile":            "?0",
		"sec-ch-ua-platform":          `"` + platform + `"`,
		"sec-ch-ua-full-version-list": brandList(version, true),
		"sec-ch-ua-model":             `""`,
	}
	languages := p.languages()
	if languages == "" && app.OS == "linux" {
		languages = app.linuxLanguages()
	}
	if languages != "" {
		headers["accept-language"] = acceptLanguage(languages)
	}
	if app.OS == "linux" {
		// Chrome 151 on Linux says its system's version empty (18/12/2026, a real request to a page that asked it).
		headers["sec-ch-ua-platform-version"] = `""`
	}
	if app.OS == "darwin" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if out, err := app.Exec(ctx, "/usr/bin/sw_vers", "-productVersion"); err == nil {
			if v := macVersion(strings.TrimSpace(string(out))); v != "" {
				headers["sec-ch-ua-platform-version"] = `"` + v + `"`
			}
		}
	}
	return headers, nil
}

// macVersion writes the system's version in three parts, as Chrome says it: 26.6.2, 26.1.0.
func macVersion(v string) string {
	parts := strings.Split(v, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return ""
	}
	for _, part := range parts {
		if _, err := strconv.Atoi(part); err != nil {
			return ""
		}
	}
	for len(parts) < 3 {
		parts = append(parts, "0")
	}
	return strings.Join(parts, ".")
}

// languages reads the languages a profile's pages are asked in: Chrome's own setting.
func (p Profile) languages() string {
	var prefs struct {
		Intl struct {
			Accept   string `json:"accept_languages"`
			Selected string `json:"selected_languages"`
		} `json:"intl"`
	}
	raw, err := os.ReadFile(filepath.Join(p.Browser.Root, p.Dir, "Preferences"))
	if err != nil || json.Unmarshal(raw, &prefs) != nil {
		return ""
	}
	if prefs.Intl.Accept != "" {
		return prefs.Intl.Accept
	}
	return prefs.Intl.Selected
}

// linuxLanguages gives the languages a Linux Chrome asks pages in when its profile sets none: its own default,
// from the system's locale. Only the English one is known: a fresh profile of Chrome 151, in an English system,
// sent "en-US,en;q=0.9" (18/12/2026). Another locale gives nothing rather than a guess.
func (app *App) linuxLanguages() string {
	locale := ""
	for _, name := range []string{"LANGUAGE", "LC_ALL", "LC_MESSAGES", "LANG"} {
		if value := strings.TrimSpace(app.Env(name)); value != "" {
			locale = strings.SplitN(value, ":", 2)[0]
			break
		}
	}
	locale = strings.SplitN(strings.SplitN(locale, ".", 2)[0], "@", 2)[0]
	switch locale {
	case "", "C", "POSIX", "en_US", "en":
		return "en-US,en"
	}
	return ""
}
