package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"time"
)

// When no one is signed in to the site, the person signs in where they always do: their own Chrome, in its own
// profile, with its saved passwords and the device the site already knows. lobstr opens the site there and watches
// the profile's cookie store until a member's session appears; nothing is typed into lobstr, and nothing of the
// person's browsing is touched. Chrome writes its cookies to disk every 30 seconds at most: that is the wait.

// signInWait is how long a person has to sign in.
const signInWait = 10 * time.Minute

func (app *App) waitForSignIn(b Browser, p Profile, site Site, t Target, keys storeKeys, before *jar) (session, error) {
	if err := app.OpenInChrome(b, p, t.SignIn); err != nil {
		return session{}, fail("browser_not_opened", b.Title+" could not be opened: "+err.Error()+".",
			"Sign in at "+t.SignIn+" in "+b.Title+" ("+p.Label()+"), then run this again.")
	}
	if app.JSON {
		line, _ := json.Marshal(map[string]any{"object": "sign_in", "status": "waiting", "site": site.ID, "url": t.SignIn,
			"browser": b.ID, "profile": p.Dir, "profile_name": p.Name, "expires_in": int(signInWait.Seconds())})
		fmt.Fprintln(app.Err, string(line))
	} else {
		fmt.Fprintf(app.Err, "Sign in to %s in the %s window that opened (profile %s).\n", site.Title, b.Title, p.Label())
		fmt.Fprintln(app.Err, app.dim("Waiting for you… "+b.Title+" saves a sign-in within 30 seconds, and lobstr goes on as soon as it is there. Ctrl-C to stop."))
	}
	for i := 0; i < int(signInWait/time.Second); i++ {
		app.Sleep(time.Second)
		j, err := readJar(p.cookiesPath(), t.Hosts, app.Now())
		if err != nil {
			continue // the browser writing its store at that very moment: the next look reads it
		}
		own := j.forHosts(t.Hosts)
		if !signedIn(own, t, keys) || (before != nil && sameLogin(before, own, t)) {
			continue
		}
		if !app.JSON {
			fmt.Fprintf(app.Err, "%s Signed in to %s.\n", app.ok(), site.Title)
		}
		return session{profile: p, target: t, jar: own}, nil
	}
	return session{}, fail("not_signed_in", fmt.Sprintf("No sign-in to %s came within %d minutes.", site.Title, int(signInWait.Minutes())),
		"Run this again once you are signed in.")
}

// openInChrome opens a page in one profile of the person's Chrome: a new tab when Chrome runs (the page goes to it),
// Chrome itself otherwise.
func (app *App) openInChrome(b Browser, p Profile, url string) error {
	args := []string{"--profile-directory=" + p.Dir}
	if app.Env("LOBSTR_CHROME_DIR") != "" {
		args = append(args, "--user-data-dir="+b.Root)
	}
	args = append(args, url)
	switch app.OS {
	case "darwin":
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, err := app.Exec(ctx, "/usr/bin/open", append([]string{"-na", "Google Chrome", "--args"}, args...)...)
		return err
	case "linux":
		for _, name := range []string{"google-chrome", "google-chrome-stable"} {
			path, err := app.LookPath(name)
			if err != nil {
				continue
			}
			cmd := exec.Command(path, args...)
			if err := cmd.Start(); err != nil {
				return err
			}
			return cmd.Process.Release()
		}
		return errors.New("google-chrome is not on the PATH")
	}
	return errors.New("not on " + filepath.Base(app.OS))
}

// sayDryRunSignIn says what a connection would do when no one is signed in.
func (app *App) sayDryRunSignIn(site Site, t Target, p Profile) error {
	if !app.human() {
		app.printValue(map[string]any{"dry_run": true, "site": site.ID, "target": t.Label, "signed_in": false,
			"would_open": t.SignIn, "browser": p.Browser.ID, "profile": p.Dir, "profile_name": p.Name})
		return nil
	}
	fmt.Fprintf(app.Out, "No %s session in %s. lobstr would open %s in profile %s and wait for you to sign in.\n",
		site.Title, p.Browser.Title, t.SignIn, p.Label())
	return nil
}
