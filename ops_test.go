package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
)

// service stands in for api.lobstr.io's run and sign-in routes.
type service struct {
	runs      []map[string]any
	keys      []string // Idempotency-Key of each run
	agents    []string
	failFirst int // how many runs answer 503 before the first good one
	polls     int
	pending   int // how many polls answer authorization_pending
	identity  map[string]any
}

func (s *service) handler(t *testing.T) http.Handler {
	write := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		switch r.Method + " " + r.URL.Path {
		case "POST /v2/run":
			if r.Header.Get("Authorization") != "Bearer test-key" {
				write(w, 401, map[string]any{"error": map[string]any{"code": "invalid_api_key", "message": "This API key is not valid."}})
				return
			}
			s.keys = append(s.keys, r.Header.Get("Idempotency-Key"))
			s.agents = append(s.agents, r.Header.Get("User-Agent"))
			if s.failFirst > 0 {
				s.failFirst--
				write(w, 503, map[string]any{"error": map[string]any{"code": "site_unavailable", "message": "The site did not answer.", "retryable": true, "retry_after": 0}})
				return
			}
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			s.runs = append(s.runs, body)
			page := 1
			if options, ok := body["options"].(map[string]any); ok {
				if p, ok := options["page"].(float64); ok {
					page = int(p)
				}
			}
			answer := map[string]any{"object": "run", "id": "run_1", "count": 2, "cost": map[string]any{"credits": 1},
				"balance": map[string]any{"credits": 1234 - page}, "next": nil,
				"results": []map[string]any{{"name": "Bakery " + string(rune('A'+2*page-2))}, {"name": "Bakery " + string(rune('A'+2*page-1))}}}
			if page < 3 {
				answer["next"] = map[string]any{"source": body["source"], "operation": body["operation"], "options": map[string]any{"query": "bakeries", "page": page + 1}}
			}
			write(w, 200, answer)
		case "GET /.well-known/oauth-authorization-server":
			write(w, 404, map[string]any{})
		case "POST /v1/agent/identity":
			_ = json.Unmarshal(raw, &s.identity)
			write(w, 200, map[string]any{"registration_id": "reg_1", "claim_token": "clm_secret",
				"claim": map[string]any{"user_code": "482913", "verification_uri": "https://app.lobstr.io/agent/claim?attempt=abc", "expires_in": 600, "interval": 5}})
		case "POST /v1/oauth2/token":
			form, _ := url.ParseQuery(string(raw))
			if form.Get("claim_token") != "clm_secret" || form.Get("grant_type") != "urn:workos:agent-auth:grant-type:claim" {
				write(w, 400, map[string]any{"error": "invalid_grant"})
				return
			}
			s.polls++
			if s.polls <= s.pending {
				write(w, 400, map[string]any{"error": "authorization_pending"})
				return
			}
			write(w, 200, map[string]any{"access_token": "the-account-key", "token_type": "Bearer", "expires_in": 0, "scope": "api"})
		case "GET /v2/me":
			if r.Header.Get("Authorization") != "Bearer pasted-key" {
				write(w, 401, map[string]any{"error": map[string]any{"code": "invalid_api_key", "message": "This API key is not valid."}})
				return
			}
			write(w, 200, map[string]any{"object": "user", "id": "usr_1", "email": "ada@example.com"})
		default:
			write(w, 404, map[string]any{"error": map[string]any{"code": "not_found", "message": "No such route."}})
		}
	})
}

func withService(t *testing.T) (*machine, *service) {
	m := newMachine(t)
	s := &service{}
	server := httptest.NewServer(s.handler(t))
	t.Cleanup(server.Close)
	m.env["LOBSTR_API_URL"] = server.URL
	m.app.HTTP = server.Client()
	return m, s
}

func TestRunOnePage(t *testing.T) {
	m, s := withService(t)
	m.app.ErrTTY = true
	code := m.run("run", "google_maps/places/search", "query=bakeries in Austin, TX", "near.lat=30.27", "--limit", "5", "--fields", "name, phone")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, m.err)
	}
	sent, _ := json.Marshal(s.runs[0])
	want := `{"fields":["name","phone"],"limit":5,"operation":"places/search","options":{"near":{"lat":30.27},"query":"bakeries in Austin, TX"},"source":"google_maps"}`
	if string(sent) != want {
		t.Errorf("sent:\n got %s\nwant %s", sent, want)
	}
	if len(s.keys[0]) != 36 || !strings.HasPrefix(s.agents[0], "lobstr-cli/") {
		t.Errorf("Idempotency-Key %q, User-Agent %q", s.keys[0], s.agents[0])
	}
	var answer map[string]any
	if err := json.Unmarshal(m.out.Bytes(), &answer); err != nil || answer["id"] != "run_1" {
		t.Errorf("stdout is not the run: %s", m.out)
	}
	if got := strings.TrimSpace(m.err.String()); got != "2 records · 1 credit · 1,233 credits left · more pages: --all" {
		t.Errorf("summary: %q", got)
	}
}

func TestRunEveryPageAndStop(t *testing.T) {
	m, s := withService(t)
	if code := m.run("run", "google_maps/places/search", "query=bakeries", "--all", "--jsonl"); code != 0 {
		t.Fatalf("exit %d: %s", code, m.err)
	}
	if got := strings.Count(m.out.String(), "\n"); got != 6 || len(s.runs) != 3 {
		t.Errorf("want 6 records over 3 calls, got %d over %d: %s", got, len(s.runs), m.out)
	}
	if s.keys[0] == s.keys[1] {
		t.Errorf("each page is its own call: its own Idempotency-Key")
	}
	s.runs = nil
	if code := m.run("run", "google_maps/places/search", "query=bakeries", "--max-records", "3"); code != 0 {
		t.Fatalf("exit %d: %s", code, m.err)
	}
	var records []map[string]any
	if err := json.Unmarshal(m.out.Bytes(), &records); err != nil || len(records) != 3 || len(s.runs) != 2 {
		t.Errorf("want 3 records over 2 calls, got %d over %d", len(records), len(s.runs))
	}
}

func TestRunIsRetriedWithItsKey(t *testing.T) {
	m, s := withService(t)
	s.failFirst = 2
	if code := m.run("run", "google_maps/places/search", "query=bakeries"); code != 0 {
		t.Fatalf("exit %d: %s", code, m.err)
	}
	if len(s.keys) != 3 || s.keys[0] != s.keys[1] || s.keys[1] != s.keys[2] {
		t.Errorf("a retried call keeps its Idempotency-Key: %v", s.keys)
	}
	s.failFirst, s.keys = 3, nil
	if code := m.run("run", "google_maps/places/search", "query=bakeries"); code != 1 || !strings.Contains(m.err.String(), "The site did not answer") {
		t.Errorf("exit %d: %s", code, m.err)
	}
}

func TestRunSaysMistakes(t *testing.T) {
	m, _ := withService(t)
	for _, args := range [][]string{{"run"}, {"run", "places"}, {"run", "a/b/c", "query"}, {"run", "a/b/c", "--limit", "0"}, {"nope"}} {
		if code := m.run(args...); code != 2 {
			t.Errorf("%v: exit %d, want 2: %s", args, code, m.err)
		}
	}
	m.env["LOBSTR_API_KEY"] = ""
	if code := m.run("run", "a/b/c"); code != 1 || !strings.Contains(m.err.String(), "lobstr login") {
		t.Errorf("exit %d: %s", code, m.err)
	}
}

func TestLoginWithACode(t *testing.T) {
	m, s := withService(t)
	m.env["LOBSTR_API_KEY"] = ""
	s.pending = 2
	opened := ""
	m.app.OpenURL = func(u string) error { opened = u; return nil }
	if code := m.run("login", "ada@example.com"); code != 0 {
		t.Fatalf("exit %d: %s", code, m.err)
	}
	if s.identity["type"] != "service_auth" || s.identity["login_hint"] != "ada@example.com" || s.polls != 3 {
		t.Errorf("registration %v, polls %d", s.identity, s.polls)
	}
	if opened != "https://app.lobstr.io/agent/claim?attempt=abc" || !strings.Contains(m.err.String(), "482 913") {
		t.Errorf("opened %q, said %q", opened, m.err)
	}
	info, err := os.Stat(m.app.credentialsPath())
	must(t, err)
	if info.Mode().Perm() != 0o600 || m.app.readCredentials().APIKey != "the-account-key" {
		t.Errorf("credentials: mode %v, %+v", info.Mode().Perm(), m.app.readCredentials())
	}
	for _, secret := range []string{"clm_secret", "the-account-key"} {
		if strings.Contains(m.out.String()+m.err.String(), secret) {
			t.Errorf("a secret was written: %s", secret)
		}
	}
	if code := m.run("logout"); code != 0 || m.app.readCredentials().APIKey != "" {
		t.Errorf("exit %d, key still kept", code)
	}
}

func TestLoginWithAKey(t *testing.T) {
	m, _ := withService(t)
	m.env["LOBSTR_API_KEY"] = ""
	m.app.In = strings.NewReader("pasted-key\n")
	if code := m.run("login", "--key"); code != 0 || m.app.readCredentials().Email != "ada@example.com" {
		t.Errorf("exit %d: %s", code, m.err)
	}
	m.app.In = strings.NewReader("wrong\n")
	if code := m.run("login", "--key"); code != 1 || m.app.readCredentials().APIKey != "pasted-key" {
		t.Errorf("a refused key must not replace the kept one: exit %d", code)
	}
}
