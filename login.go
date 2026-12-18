package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Signing in follows lobstr.io's auth.md (https://www.lobstr.io/auth.md, the service_auth flow): the command names
// the person's email, shows a 6-digit code, the person types it on app.lobstr.io once signed in, and the command
// receives the account's API key. No key to copy, no password seen by the command.

const helpLogin = `lobstr login [email] [--key] [--no-browser]

Sign in. lobstr shows a 6-digit code and opens app.lobstr.io: sign in there (or sign up, free: 100 credits a
month, no card), type the code, and this terminal is connected. The key is kept in $HOME/.lobstr/credentials.json,
readable by you only.

  lobstr login                     asks for your email
  lobstr login ada@example.com
  lobstr login --key               paste an API key instead (from https://app.lobstr.io/dashboard/api)

  --no-browser   do not open the page: print the link (a machine without a screen, an agent)

LOBSTR_API_KEY, when set, is used before the key kept here.
`

const helpLogout = `lobstr logout

Forget the key kept on this machine. The key itself stays valid: rotate it on https://app.lobstr.io/dashboard/api
to end it everywhere.
`

const helpWhoami = `lobstr whoami

The account this terminal is signed in to.
`

type identityAnswer struct {
	ClaimToken string `json:"claim_token"`
	Claim      struct {
		UserCode        string  `json:"user_code"`
		VerificationURI string  `json:"verification_uri"`
		ExpiresIn       float64 `json:"expires_in"`
		Interval        float64 `json:"interval"`
	} `json:"claim"`
}

type oauthError struct {
	Error       string `json:"error"`
	Description string `json:"error_description"`
}

func cmdLogin(app *App, argv []string) error {
	args, err := parseArgs(argv, map[string]bool{"key": false, "no-browser": false})
	if err != nil {
		return err
	}
	if args.has("key") {
		return loginWithKey(app)
	}
	email := ""
	if len(args.pos) > 0 {
		email = args.pos[0]
	} else if app.InTTY && app.ErrTTY {
		email = app.ask("Email of your lobstr.io account (or the one to create it with): ")
	}
	email = strings.TrimSpace(email)
	if !strings.Contains(email, "@") {
		return usagef("Which email? As: lobstr login ada@example.com.")
	}
	api := app.api()
	identityURL, tokenURL := api.base+"/v1/agent/identity", api.base+"/v1/oauth2/token"
	// The service's own word on where to register and to poll wins over what is written here (auth.md, step 1).
	if raw, err := api.plain("GET", api.base+"/.well-known/oauth-authorization-server", "", nil); err == nil {
		var meta struct {
			TokenEndpoint string `json:"token_endpoint"`
			AgentAuth     struct {
				IdentityEndpoint string `json:"identity_endpoint"`
			} `json:"agent_auth"`
		}
		if json.Unmarshal(raw, &meta) == nil {
			if strings.HasPrefix(meta.TokenEndpoint, "https://") {
				tokenURL = meta.TokenEndpoint
			}
			if strings.HasPrefix(meta.AgentAuth.IdentityEndpoint, "https://") {
				identityURL = meta.AgentAuth.IdentityEndpoint
			}
		}
	}
	body, _ := json.Marshal(map[string]string{"type": "service_auth", "login_hint": email, "client_name": "lobstr CLI"})
	raw, err := api.plain("POST", identityURL, "application/json", body)
	if err != nil {
		return loginRefused(err)
	}
	var reg identityAnswer
	if json.Unmarshal(raw, &reg) != nil || reg.ClaimToken == "" || reg.Claim.UserCode == "" {
		return fmt.Errorf("lobstr.io's answer is not the registration we read")
	}
	link, code := reg.Claim.VerificationURI, reg.Claim.UserCode
	opened := false
	if !args.has("no-browser") && !app.JSON {
		opened = app.OpenURL(link) == nil
	}
	if app.JSON {
		line, _ := json.Marshal(map[string]any{"object": "login", "status": "pending", "email": email, "user_code": code,
			"verification_uri": link, "expires_in": reg.Claim.ExpiresIn})
		fmt.Fprintln(app.Err, string(line))
	} else {
		fmt.Fprintf(app.Err, "\n  Your code: %s\n\n", app.paint("1", spaced(code)))
		if opened {
			fmt.Fprintf(app.Err, "Your browser is opening app.lobstr.io: sign in as %s and type the code.\n%s\n", email, app.dim(link))
		} else {
			fmt.Fprintf(app.Err, "Open this link, sign in as %s and type the code:\n%s\n", email, link)
		}
		fmt.Fprintln(app.Err, app.dim("Waiting for you (the code is valid 10 minutes)…"))
	}
	interval := time.Duration(max(reg.Claim.Interval, 2) * float64(time.Second))
	deadline := app.Now().Add(time.Duration(max(reg.Claim.ExpiresIn, 60) * float64(time.Second)))
	form := url.Values{"grant_type": {"urn:workos:agent-auth:grant-type:claim"}, "claim_token": {reg.ClaimToken}}
	for app.Now().Before(deadline) {
		app.Sleep(interval)
		raw, err := api.plain("POST", tokenURL, "application/x-www-form-urlencoded", []byte(form.Encode()))
		if err == nil {
			var token struct {
				AccessToken string `json:"access_token"`
			}
			if json.Unmarshal(raw, &token) != nil || token.AccessToken == "" {
				return fmt.Errorf("lobstr.io's answer holds no key")
			}
			if err := app.writeCredentials(credentials{APIKey: token.AccessToken, Email: email}); err != nil {
				return fail("credentials_not_kept", "The key could not be kept in "+app.credentialsPath()+": "+err.Error(), "")
			}
			return app.sayLogin(email)
		}
		refused, isOAuth := err.(*oauthRefusal)
		if !isOAuth {
			continue // the network, for a moment: the next poll says
		}
		switch refused.code {
		case "authorization_pending":
		case "slow_down":
			interval += 5 * time.Second
		case "expired_token":
			return fail("login_expired", "The code expired before it was typed, or was mistyped too often.", "Run lobstr login again for a new one.")
		default:
			return fail("login_refused", "lobstr.io refused the sign-in: "+firstOf(refused.description, refused.code)+".", "Run lobstr login again.")
		}
	}
	return fail("login_expired", "The code expired before it was typed.", "Run lobstr login again for a new one.")
}

// spaced writes a code in two halves: 482 913.
func spaced(code string) string {
	if len(code) == 6 {
		return code[:3] + " " + code[3:]
	}
	return code
}

func loginRefused(err error) error {
	refused, ok := err.(*oauthRefusal)
	if !ok {
		return err
	}
	switch refused.code {
	case "invalid_login_hint":
		return usagef("That is not an email lobstr.io takes. As: lobstr login ada@example.com.")
	case "signup_not_permitted":
		return fail(refused.code, "lobstr.io does not take this email provider.", "Sign in with another email.")
	case "rate_limit_exceeded":
		return fail(refused.code, "Too many sign-ins were started for this email or from this network in the last hour.",
			"Wait a little, or paste your key: lobstr login --key")
	}
	return fail(firstOf(refused.code, "login_refused"), "lobstr.io refused the sign-in: "+firstOf(refused.description, refused.code)+".", "")
}

func loginWithKey(app *App) error {
	var key string
	if app.InTTY {
		fmt.Fprint(app.Err, "API key (from https://app.lobstr.io/dashboard/api), not shown as you paste: ")
		read, err := app.ReadSecret()
		fmt.Fprintln(app.Err)
		if err != nil {
			return err
		}
		key = read
	} else {
		raw, _ := io.ReadAll(io.LimitReader(app.In, 4096))
		key = string(raw)
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return usagef("No key was given. Paste it when asked, or pipe it: lobstr login --key < key.txt")
	}
	probe := &API{app: app, base: app.api().base, key: key}
	email, err := probe.me()
	if err != nil {
		return err
	}
	if err := app.writeCredentials(credentials{APIKey: key, Email: email}); err != nil {
		return fail("credentials_not_kept", "The key could not be kept in "+app.credentialsPath()+": "+err.Error(), "")
	}
	return app.sayLogin(email)
}

func (app *App) sayLogin(email string) error {
	if app.JSON || !app.OutTTY {
		app.printValue(map[string]any{"object": "login", "status": "signed_in", "email": email})
		return nil
	}
	fmt.Fprintf(app.Out, "%s Signed in as %s.\n", app.ok(), email)
	app.note("%s", app.dim(`Try: lobstr run google_maps/places/search query="bakeries in Austin, TX" --limit 3`))
	return nil
}

// me asks the API whose key this is.
func (a *API) me() (string, error) {
	raw, err := a.get("/v2/me", nil, true)
	if err != nil {
		return "", err
	}
	var user struct {
		Email string `json:"email"`
	}
	_ = json.Unmarshal(raw, &user)
	return user.Email, nil
}

func cmdWhoami(app *App, argv []string) error {
	if _, err := parseArgs(argv, map[string]bool{}); err != nil {
		return err
	}
	api := app.api()
	raw, err := api.get("/v2/me", nil, true)
	if err != nil {
		return err
	}
	if !app.human() {
		app.printJSON(raw)
		return nil
	}
	var user struct {
		Email string `json:"email"`
	}
	_ = json.Unmarshal(raw, &user)
	from := "the key kept by lobstr login"
	if strings.TrimSpace(app.Env("LOBSTR_API_KEY")) != "" {
		from = "LOBSTR_API_KEY"
	}
	fmt.Fprintf(app.Out, "%s %s\n", user.Email, app.dim("("+from+")"))
	return nil
}

func cmdLogout(app *App, argv []string) error {
	if _, err := parseArgs(argv, map[string]bool{}); err != nil {
		return err
	}
	err := os.Remove(app.credentialsPath())
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if app.human() {
		if os.IsNotExist(err) {
			fmt.Fprintln(app.Out, "No key was kept on this machine.")
		} else {
			fmt.Fprintf(app.Out, "%s Signed out: the key kept on this machine is gone.\n", app.ok())
		}
		if strings.TrimSpace(app.Env("LOBSTR_API_KEY")) != "" {
			app.note("%s", app.dim("LOBSTR_API_KEY is still set in this shell: it keeps working."))
		}
		return nil
	}
	app.printValue(map[string]any{"object": "login", "status": "signed_out"})
	return nil
}

// oauthRefusal is an error of the sign-in's own routes: {"error": "...", "error_description": "..."}.
type oauthRefusal struct {
	status            int
	code, description string
}

func (e *oauthRefusal) Error() string { return firstOf(e.description, e.code) }

// plain sends a request to one of the sign-in's routes, which speak OAuth's errors, not the API's.
func (a *API) plain(method, target, contentType string, body []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var reader io.Reader
	if body != nil {
		reader = strings.NewReader(string(body))
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent())
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	res, err := a.app.HTTP.Do(req)
	if err != nil {
		return nil, &connError{host: req.URL.Host, cause: err}
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, &connError{host: req.URL.Host, cause: err}
	}
	if res.StatusCode >= 400 {
		var said oauthError
		_ = json.Unmarshal(raw, &said)
		if said.Error == "" {
			said.Error = fmt.Sprintf("http_%d", res.StatusCode)
		}
		return nil, &oauthRefusal{status: res.StatusCode, code: said.Error, description: said.Description}
	}
	return raw, nil
}

// runInstaller runs the install line: the same as the first install, over this one.
func runInstaller(app *App, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", installLine)
	cmd.Stdout, cmd.Stderr = app.Err, app.Err
	if err := cmd.Run(); err != nil {
		return fail("update_failed", "The update did not finish: "+err.Error(), "Run it yourself: "+installLine)
	}
	return nil
}
