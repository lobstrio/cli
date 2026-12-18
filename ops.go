package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// --- run ------------------------------------------------------------------------------------------------------------

const helpRun = `lobstr run <source/resource/verb> [key=value ...] [--limit N] [--fields a,b] [--all] [--max-records N] [--jsonl]

Run an operation. JSON out: the whole answer, or its records one a line with --jsonl.

Options are key=value: the value is read as JSON when it is valid JSON (5, true, ["a","b"]), else as a string;
dotted keys nest (near.lat=30.27). --all follows every page (each page is a call, at the operation's price), up
to --max-records.

  lobstr run google_maps/places/search query="bakeries in Austin, TX" --limit 5 --fields name,phone
  lobstr run google_maps/reviews/list place=ChIJCar0f49ZwokR6ozLV-dHNTE --all --max-records 100 --jsonl

  --limit N         only the first N records of a page
  --fields a,b      only these fields of each record
  --all             every page
  --max-records N   stop after N records (implies --all)
  --jsonl           the records only, one a line
`

type credits struct {
	Credits *float64 `json:"credits"`
}

type runAnswer struct {
	Results []json.RawMessage `json:"results"`
	Next    json.RawMessage   `json:"next"`
	Cost    *credits          `json:"cost"`
	Balance *credits          `json:"balance"`
}

func (r runAnswer) more() bool {
	next := bytes.TrimSpace(r.Next)
	return len(next) > 0 && !bytes.Equal(next, []byte("null"))
}

func cmdRun(app *App, argv []string) error {
	args, err := parseArgs(argv, map[string]bool{"limit": true, "fields": true, "all": false, "max-records": true, "jsonl": false})
	if err != nil {
		return err
	}
	if len(args.pos) == 0 {
		return usagef("Which operation? As: lobstr run google_maps/places/search query=\"bakeries in Austin, TX\". Find one with: lobstr find <words>.")
	}
	source, rest, err := splitOperation(args.pos[0])
	if err != nil {
		return err
	}
	options, err := parseOptions(args.pos[1:])
	if err != nil {
		return err
	}
	request := map[string]any{"source": source, "operation": rest, "options": options}
	if args.has("fields") {
		fields := []string{}
		for _, f := range strings.Split(args.flags["fields"], ",") {
			if f = strings.TrimSpace(f); f != "" {
				fields = append(fields, f)
			}
		}
		request["fields"] = fields
	}
	if args.has("limit") {
		n, err := positiveInt("limit", args.flags["limit"])
		if err != nil {
			return err
		}
		request["limit"] = n
	}
	maxRecords := 0
	if args.has("max-records") {
		if maxRecords, err = positiveInt("max-records", args.flags["max-records"]); err != nil {
			return err
		}
	}
	jsonl := args.has("jsonl")
	api := app.api()

	if !args.has("all") && maxRecords == 0 {
		raw, answer, err := api.run(request)
		if err != nil {
			return err
		}
		if jsonl {
			for _, record := range answer.Results {
				app.printLine(record)
			}
		} else {
			app.printJSON(raw)
		}
		app.note("%s", summary(len(answer.Results), spent(answer.Cost), left(answer.Balance), answer.more()))
		return nil
	}

	// Every page, up to --max-records: records as they come with --jsonl, else one array at the end. A page that
	// fails still leaves the records read before it written.
	var (
		kept      []json.RawMessage
		count     int
		total     float64
		remaining *float64
		failure   error
		body      any = request
	)
	for {
		_, answer, err := api.run(body)
		if err != nil {
			failure = err
			break
		}
		total += spent(answer.Cost)
		if l := left(answer.Balance); l != nil {
			remaining = l
		}
		for _, record := range answer.Results {
			if maxRecords > 0 && count >= maxRecords {
				break
			}
			if jsonl {
				app.printLine(record)
			} else {
				kept = append(kept, record)
			}
			count++
		}
		if (maxRecords > 0 && count >= maxRecords) || !answer.more() {
			break
		}
		body = answer.Next
	}
	if !jsonl {
		if kept == nil {
			kept = []json.RawMessage{}
		}
		joined, _ := json.Marshal(kept)
		app.printJSON(joined)
	}
	app.note("%s", summary(count, total, remaining, false))
	return failure
}

// run sends one page's call with its own Idempotency-Key, kept across its retries: never charged twice.
func (a *API) run(body any) ([]byte, runAnswer, error) {
	var answer runAnswer
	raw, _, err := a.do(call{method: "POST", path: "/v2/run", body: body, auth: true, idemKey: newKey(), idempotent: true})
	if err != nil {
		return nil, answer, err
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return nil, answer, fmt.Errorf("the API's answer is not the JSON we read: %w", err)
	}
	return raw, answer, nil
}

func spent(c *credits) float64 {
	if c == nil || c.Credits == nil {
		return 0
	}
	return *c.Credits
}

func left(c *credits) *float64 {
	if c == nil {
		return nil
	}
	return c.Credits
}

func summary(records int, cost float64, remaining *float64, more bool) string {
	parts := []string{plural(float64(records), "record"), plural(cost, "credit")}
	if remaining != nil {
		parts = append(parts, plural(*remaining, "credit")+" left")
	}
	if more {
		parts = append(parts, "more pages: --all")
	}
	return strings.Join(parts, " · ")
}

// splitOperation reads source/resource/verb.
func splitOperation(operation string) (string, string, error) {
	parts := strings.Split(strings.Trim(strings.TrimSpace(operation), "/"), "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return "", "", usagef("An operation is the full source/resource/verb, as google_maps/places/search: %q is not one. Find one with: lobstr find <words>.", operation)
	}
	return parts[0], parts[1] + "/" + parts[2], nil
}

func operationPath(operation string) (string, error) {
	source, rest, err := splitOperation(operation)
	if err != nil {
		return "", err
	}
	resource, verb, _ := strings.Cut(rest, "/")
	return url.PathEscape(source) + "/" + url.PathEscape(resource) + "/" + url.PathEscape(verb), nil
}

// parseValue reads a key=value's value: JSON when it is valid JSON (5, true, ["a"]), else the string as it is.
func parseValue(raw string) any {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber() // a number goes out as it was typed
	var v any
	if err := dec.Decode(&v); err != nil || dec.More() {
		return raw
	}
	return v
}

// parseOptions turns key=value pairs into the options; dotted keys nest (near.lat=30.27).
func parseOptions(pairs []string) (map[string]any, error) {
	options := map[string]any{}
	for _, pair := range pairs {
		key, raw, found := strings.Cut(pair, "=")
		if !found || key == "" {
			return nil, usagef("Options are key=value: got %q.", pair)
		}
		parts := strings.Split(key, ".")
		target := options
		for i, part := range parts {
			if part == "" {
				return nil, usagef("An empty key in %q.", pair)
			}
			if i == len(parts)-1 {
				target[part] = parseValue(raw)
				break
			}
			child, exists := target[part]
			if !exists {
				next := map[string]any{}
				target[part] = next
				target = next
				continue
			}
			next, isObject := child.(map[string]any)
			if !isObject {
				return nil, usagef("%q: %s is already a value, not an object.", pair, part)
			}
			target = next
		}
	}
	return options, nil
}

// --- find -----------------------------------------------------------------------------------------------------------

const helpFind = `lobstr find [words ...] [--jsonl]

The operations whose name, site or description holds every word, with their price. Needs no key.

  lobstr find google maps
  lobstr find reviews
  lobstr find                      every operation
`

type catalogEntry struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Summary string `json:"summary"`
	UseWhen string `json:"use_when"`
	Site    struct {
		Title string `json:"title"`
	} `json:"site"`
	Categories []string `json:"categories"`
	Price      struct {
		CreditsPerCall *float64 `json:"credits_per_call"`
	} `json:"price"`
	Requires struct {
		Account string   `json:"account"`
		When    []string `json:"when"`
	} `json:"requires"`
}

func (a *API) catalog() ([]catalogEntry, error) {
	raw, err := a.get("/v2/catalog", nil, false)
	if err != nil {
		return nil, err
	}
	var list struct {
		Data []catalogEntry `json:"data"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("the catalog is not the JSON we read: %w", err)
	}
	return list.Data, nil
}

func cmdFind(app *App, argv []string) error {
	args, err := parseArgs(argv, map[string]bool{"jsonl": false})
	if err != nil {
		return err
	}
	entries, err := app.api().catalog()
	if err != nil {
		return err
	}
	type match struct {
		ID      string   `json:"id"`
		Title   string   `json:"title"`
		Credits *float64 `json:"credits_per_call"`
		Summary string   `json:"summary"`
		Account string   `json:"account,omitempty"`
	}
	var matches []match
	for _, e := range entries {
		text := strings.ToLower(strings.Join(append([]string{e.ID, e.Title, e.Summary, e.UseWhen, e.Site.Title}, e.Categories...), " "))
		text += " " + strings.ReplaceAll(strings.ReplaceAll(strings.ToLower(e.ID), "_", " "), "/", " ")
		all := true
		for _, word := range args.pos {
			if !strings.Contains(text, strings.ToLower(word)) {
				all = false
				break
			}
		}
		if all {
			account := ""
			if e.Requires.Account != "" && len(e.Requires.When) == 0 {
				account = e.Requires.Account
			}
			matches = append(matches, match{e.ID, e.Title, e.Price.CreditsPerCall, e.Summary, account})
		}
	}
	if args.has("jsonl") {
		for _, m := range matches {
			line, _ := json.Marshal(m)
			app.printLine(line)
		}
		return nil
	}
	if !app.human() {
		if matches == nil {
			matches = []match{}
		}
		app.printValue(matches)
		return nil
	}
	if len(matches) == 0 {
		app.note("No operation holds every word of %q. Try fewer words, or `lobstr find` for all of them.", strings.Join(args.pos, " "))
		return nil
	}
	rows := make([][]string, 0, len(matches))
	for _, m := range matches {
		price := ""
		if m.Credits != nil {
			price = plural(*m.Credits, "credit")
		}
		title := m.Title
		if m.Account != "" {
			title += app.dim(" (needs your " + m.Account + " account)")
		}
		rows = append(rows, []string{m.ID, price, title})
	}
	app.table([]string{"OPERATION", "A CALL", ""}, rows)
	app.note("%s", app.dim(fmt.Sprintf("%s. What one takes and gives: lobstr get %s", plural(float64(len(matches)), "operation"), matches[0].ID)))
	return nil
}

// --- get ------------------------------------------------------------------------------------------------------------

const helpGet = `lobstr get <source/resource/verb>

An operation's contract: its options, the fields of its records, its errors, its price. The page written for
agents, in Markdown; the contract as JSON with --json. Needs no key.

  lobstr get google_maps/places/search
`

func cmdGet(app *App, argv []string) error {
	args, err := parseArgs(argv, map[string]bool{})
	if err != nil {
		return err
	}
	if len(args.pos) != 1 {
		return usagef("Which operation? As: lobstr get google_maps/places/search.")
	}
	path, err := operationPath(args.pos[0])
	if err != nil {
		return err
	}
	api := app.api()
	if app.JSON {
		raw, err := api.get("/v2/catalog/"+path, nil, false)
		if err != nil {
			return err
		}
		app.printJSON(raw)
		return nil
	}
	raw, _, err := api.do(call{method: "GET", path: "/v2/catalog/" + path + ".md", idempotent: true, accept: "text/markdown, text/plain"})
	if err != nil {
		return err
	}
	fmt.Fprintln(app.Out, strings.TrimRight(string(raw), "\n"))
	return nil
}

// --- balance, runs, feedback ----------------------------------------------------------------------------------------

const helpBalance = `lobstr balance

Your credits, and your plan with the price of one credit.
`

func cmdBalance(app *App, argv []string) error {
	if _, err := parseArgs(argv, map[string]bool{}); err != nil {
		return err
	}
	raw, err := app.api().get("/v2/balance", nil, true)
	if err != nil {
		return err
	}
	app.printJSON(raw)
	return nil
}

const helpRuns = `lobstr runs [--limit N] [--jsonl]

Your last calls, newest first: what was sent and answered. 20 by default, 100 at most.
`

func cmdRuns(app *App, argv []string) error {
	args, err := parseArgs(argv, map[string]bool{"limit": true, "jsonl": false})
	if err != nil {
		return err
	}
	query := url.Values{}
	if args.has("limit") {
		n, err := positiveInt("limit", args.flags["limit"])
		if err != nil {
			return err
		}
		query.Set("limit", fmt.Sprint(n))
	}
	raw, err := app.api().get("/v2/runs", query, true)
	if err != nil {
		return err
	}
	var list struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return fmt.Errorf("the API's answer is not the JSON we read: %w", err)
	}
	if args.has("jsonl") {
		for _, item := range list.Data {
			app.printLine(item)
		}
		return nil
	}
	if list.Data == nil {
		list.Data = []json.RawMessage{}
	}
	joined, _ := json.Marshal(list.Data)
	app.printJSON(joined)
	return nil
}

const helpFeedback = `lobstr feedback "<message>" [--operation op] [--run id]

Tell lobstr.io's team what went wrong or what you need: an error that does not explain, a missing field or
operation. Free.

  lobstr feedback "reviews/list gives no reply date" --operation google_maps/reviews/list
`

func cmdFeedback(app *App, argv []string) error {
	args, err := parseArgs(argv, map[string]bool{"operation": true, "run": true})
	if err != nil {
		return err
	}
	if len(args.pos) != 1 || strings.TrimSpace(args.pos[0]) == "" {
		return usagef("One message, in quotes: lobstr feedback \"what happened and what you expected\".")
	}
	body := map[string]any{"message": args.pos[0]}
	if args.has("operation") {
		body["operation"] = args.flags["operation"]
	}
	if args.has("run") {
		body["run"] = args.flags["run"]
	}
	raw, _, err := app.api().do(call{method: "POST", path: "/v2/feedback", body: body, auth: true})
	if err != nil {
		return err
	}
	if app.human() {
		fmt.Fprintf(app.Out, "%s Sent to lobstr.io's team. Thank you.\n", app.ok())
		return nil
	}
	app.printJSON(raw)
	return nil
}

// --- update ---------------------------------------------------------------------------------------------------------

const helpUpdate = `lobstr update

Install the latest lobstr over this one: the same line as the first install.
`

const installLine = "curl -fsSL https://lobstr.io/install | sh"

func cmdUpdate(app *App, argv []string) error {
	if _, err := parseArgs(argv, map[string]bool{}); err != nil {
		return err
	}
	if app.OS == "windows" {
		return fail("unsupported", "lobstr update is not there on Windows yet.", "Install again from https://docs.lobstr.io/cli")
	}
	app.note("%s", app.dim(installLine))
	return runInstaller(app, 5*time.Minute)
}
