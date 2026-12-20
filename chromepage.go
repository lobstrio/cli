package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// screenPage is the page Chrome opens to say what LinkedIn's page reads of the machine: LinkedIn's own lines
// (static.licdn.com, 20/12/2026), sent back to lobstr as JSON.stringify writes them.
const screenPage = `<!doctype html><meta charset="utf-8"><title>lobstr</title>
<body style="font:14px system-ui,sans-serif;margin:24px">Reading the screen as Chrome sees it…
<script>
const d = {timezoneOffset: -new Date().getTimezoneOffset() / 60};
if (window.Intl) d.timezone = new Intl.DateTimeFormat().resolvedOptions().timeZone;
d.displayDensity = window.devicePixelRatio;
d.displayWidth = window.screen.width * window.devicePixelRatio;
d.displayHeight = window.screen.height * window.devicePixelRatio;
fetch(location.pathname, {method: "POST", body: JSON.stringify(d)}).then(() => { document.body.textContent = "Done."; });
</script>`

// chromeScreen asks Chrome what LinkedIn's page reads of this machine (Linux): Chrome opens a small window on a
// profile of its own, made for it and removed after, at a page lobstr serves on 127.0.0.1; the page reads the time
// zone and the screen as LinkedIn's does, sends them back, and the window closes. The person's Chrome and its
// profiles are not touched.
func (app *App) chromeScreen() (map[string]json.RawMessage, error) {
	if app.Env("DISPLAY") == "" && app.Env("WAYLAND_DISPLAY") == "" {
		return nil, fail("no_display", "LinkedIn accounts connect from the desktop Chrome runs on: lobstr asks Chrome for the screen LinkedIn's page sees, and there is no screen here.",
			"Run it in your desktop session, or connect it with the lobstr.io extension: https://docs.lobstr.io/accounts")
	}
	chrome, err := app.linuxChrome()
	if err != nil {
		return nil, fail("screen_unknown", "Could not find Chrome to read the screen LinkedIn's page sees: "+err.Error()+".", "")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	token := make([]byte, 16)
	_, _ = rand.Read(token)
	path := "/" + hex.EncodeToString(token)
	said := make(chan []byte, 1)
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path != path:
			http.NotFound(w, r)
		case r.Method == http.MethodGet:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, screenPage)
		case r.Method == http.MethodPost:
			body, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
			select {
			case said <- body:
			default:
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()
	profile, err := os.MkdirTemp("", "lobstr-screen-")
	if err != nil {
		return nil, err
	}
	defer removeProfile(profile)
	if app.ErrTTY && !app.JSON {
		fmt.Fprintln(app.Err, "Reading the screen as Chrome sees it: a small Chrome window opens and closes.")
	}
	stop, err := app.StartChrome(chrome, "--user-data-dir="+profile, "--no-first-run", "--no-default-browser-check",
		"--password-store=basic", "--window-size=480,160", "--app=http://"+listener.Addr().String()+path)
	if err != nil {
		return nil, fail("screen_unknown", "Could not open Chrome to read the screen LinkedIn's page sees.", "")
	}
	defer stop()
	select {
	case body := <-said:
		return deviceValues(body)
	case <-time.After(30 * time.Second):
		return nil, fail("screen_unknown", "Chrome did not say the screen LinkedIn's page sees within 30 seconds.", "")
	}
}

// deviceValues keeps what the page said, each value as JSON.stringify wrote it, once it is all there.
func deviceValues(body []byte) (map[string]json.RawMessage, error) {
	var values map[string]json.RawMessage
	bad := fail("screen_unknown", "Chrome did not say the screen LinkedIn's page sees.", "")
	if json.Unmarshal(body, &values) != nil {
		return nil, bad
	}
	var zone string
	if json.Unmarshal(values["timezone"], &zone) != nil || zone == "" {
		return nil, bad
	}
	var offset float64
	if json.Unmarshal(values["timezoneOffset"], &offset) != nil {
		return nil, bad
	}
	for _, k := range []string{"displayDensity", "displayWidth", "displayHeight"} {
		var n float64
		if json.Unmarshal(values[k], &n) != nil || n <= 0 {
			return nil, bad
		}
	}
	return values, nil
}

// linuxChrome says where Google Chrome is on Linux.
func (app *App) linuxChrome() (string, error) {
	for _, name := range []string{"google-chrome", "google-chrome-stable"} {
		if path, err := app.LookPath(name); err == nil {
			return path, nil
		}
	}
	return "", errors.New("google-chrome is not on the PATH")
}

// startChrome starts Chrome in a process group of its own and gives what stops it: asked to quit, as its window's
// close does, then every process it started (its network service still writes in the profile after the browser
// left: seen on Linux, 20/12/2026).
func startChrome(path string, args ...string) (func(), error) {
	cmd := exec.Command(path, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	return func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
	}, nil
}

// removeProfile removes the profile Chrome had, once nothing writes in it any more.
func removeProfile(dir string) {
	for i := 0; i < 20; i++ {
		if os.RemoveAll(dir) == nil {
			time.Sleep(100 * time.Millisecond)
			if _, err := os.Stat(dir); os.IsNotExist(err) {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
}
