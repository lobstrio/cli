package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"golang.org/x/term"
)

// App is one run of the command: its streams, its environment and the few doors it has on the machine. Tests
// replace the doors; nothing else in the program reaches the machine by itself.
type App struct {
	In     io.Reader
	Out    io.Writer
	Err    io.Writer
	InTTY  bool
	OutTTY bool
	ErrTTY bool
	JSON   bool // --json: data only, compact; errors as JSON on stderr
	Color  bool

	Env   func(string) string
	Home  string
	OS    string // runtime.GOOS
	HTTP  *http.Client
	Now   func() time.Time
	Sleep func(time.Duration)

	// Exec runs a program and returns what it wrote to stdout.
	Exec func(ctx context.Context, name string, args ...string) ([]byte, error)
	// RunApp runs another app's own command and returns what it said; on a terminal the command speaks to the
	// person itself (some open a sign-in and wait for it) and nothing is returned.
	RunApp func(ctx context.Context, name string, args ...string) ([]byte, error)
	// LookPath says where a program is, or an error.
	LookPath func(name string) (string, error)
	// OpenURL opens a page in the person's browser.
	OpenURL func(url string) error
	// LocalZone gives the system's time zone, as Asia/Jerusalem.
	LocalZone func() (string, error)
	// OpenInChrome opens a page in one profile of the person's Chrome.
	OpenInChrome func(b Browser, p Profile, url string) error
	// StartChrome starts Chrome with these arguments and gives what stops it.
	StartChrome func(path string, args ...string) (stop func(), err error)
	// ReadSecret reads a line the terminal does not echo.
	ReadSecret func() (string, error)
}

func newApp() *App {
	home, _ := os.UserHomeDir()
	app := &App{
		In: os.Stdin, Out: os.Stdout, Err: os.Stderr,
		InTTY:  term.IsTerminal(int(os.Stdin.Fd())),
		OutTTY: term.IsTerminal(int(os.Stdout.Fd())),
		ErrTTY: term.IsTerminal(int(os.Stderr.Fd())),
		Env:    os.Getenv,
		Home:   home,
		OS:     runtime.GOOS,
		HTTP:   &http.Client{},
		Now:    time.Now,
		Sleep:  time.Sleep,
		Exec: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return exec.CommandContext(ctx, name, args...).Output()
		},
		LookPath: exec.LookPath,
		ReadSecret: func() (string, error) {
			b, err := term.ReadPassword(int(os.Stdin.Fd()))
			return string(b), err
		},
	}
	app.OpenURL = app.openURL
	app.OpenInChrome = app.openInChrome
	app.LocalZone = localZone
	app.StartChrome = startChrome
	app.RunApp = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, name, args...)
		if app.ErrTTY && !app.JSON {
			cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stderr, os.Stderr
			return nil, cmd.Run()
		}
		return cmd.CombinedOutput()
	}
	app.Color = app.ErrTTY && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
	return app
}

func (app *App) openURL(url string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	switch app.OS {
	case "darwin":
		_, err := app.Exec(ctx, "open", url)
		return err
	case "windows":
		_, err := app.Exec(ctx, "rundll32", "url.dll,FileProtocolHandler", url)
		return err
	default:
		_, err := app.Exec(ctx, "xdg-open", url)
		return err
	}
}

// --- errors ---------------------------------------------------------------------------------------------------------

// usageError is a mistake in the command line itself: exit code 2.
type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func usagef(format string, a ...any) error { return &usageError{fmt.Sprintf(format, a...)} }

// cliError is what the machine or the person's setup said no to: exit code 1. `hint` is what to do next.
type cliError struct{ code, msg, hint string }

func (e *cliError) Error() string { return e.msg }

func fail(code, msg, hint string) error { return &cliError{code, msg, hint} }

var errInterrupted = errors.New("interrupted")

// errQuiet ends the command with exit code 1 when what went wrong was already said.
var errQuiet = errors.New("already said")

// sayError writes one error: plain lines for a person, one JSON object with --json.
func (app *App) sayError(code, msg, hint, docURL, requestID string) {
	if app.JSON {
		body := map[string]string{"code": code, "message": msg}
		if hint != "" {
			body["hint"] = hint
		}
		if docURL != "" {
			body["doc_url"] = docURL
		}
		if requestID != "" {
			body["request_id"] = requestID
		}
		line, _ := json.Marshal(map[string]any{"error": body})
		fmt.Fprintln(app.Err, string(line))
		return
	}
	fmt.Fprintf(app.Err, "%s %s\n", app.paint("31", "error:"), msg)
	if hint != "" {
		fmt.Fprintln(app.Err, hint)
	}
	if docURL != "" {
		fmt.Fprintln(app.Err, app.paint("2", docURL))
	}
}

// --- output ---------------------------------------------------------------------------------------------------------

// paint colours text for a terminal; elsewhere it is the text.
func (app *App) paint(code, text string) string {
	if !app.Color {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

func (app *App) ok() string          { return app.paint("32", "✓") }
func (app *App) dim(s string) string { return app.paint("2", s) }

// human says whether stdout is read by a person: a terminal, and no --json.
func (app *App) human() bool { return app.OutTTY && !app.JSON }

// note writes a line for a person on stderr; nothing when stderr is not a terminal or with --json.
func (app *App) note(format string, a ...any) {
	if app.ErrTTY && !app.JSON {
		fmt.Fprintf(app.Err, format+"\n", a...)
	}
}

// printJSON writes JSON as it came: indented on a terminal, on one line elsewhere.
func (app *App) printJSON(raw []byte) {
	var buf bytes.Buffer
	if app.human() {
		if json.Indent(&buf, raw, "", "  ") == nil {
			fmt.Fprintln(app.Out, buf.String())
			return
		}
	} else if json.Compact(&buf, raw) == nil {
		fmt.Fprintln(app.Out, buf.String())
		return
	}
	fmt.Fprintln(app.Out, strings.TrimSpace(string(raw)))
}

// printValue writes a value we built as JSON.
func (app *App) printValue(v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	app.printJSON(buf.Bytes())
}

// printLine writes one JSON value on one line (JSON Lines).
func (app *App) printLine(raw []byte) {
	var buf bytes.Buffer
	if json.Compact(&buf, raw) != nil {
		buf.Reset()
		buf.Write(bytes.TrimSpace(raw))
	}
	fmt.Fprintln(app.Out, buf.String())
}

// table writes aligned columns; the header is dimmed.
func (app *App) table(header []string, rows [][]string) {
	width := make([]int, len(header))
	for i, h := range header {
		width[i] = len([]rune(h))
	}
	for _, row := range rows {
		for i, cell := range row {
			if n := len([]rune(cell)); i < len(width) && n > width[i] {
				width[i] = n
			}
		}
	}
	line := func(cells []string) string {
		var b strings.Builder
		for i, cell := range cells {
			if i == len(cells)-1 {
				b.WriteString(cell)
				break
			}
			b.WriteString(cell)
			b.WriteString(strings.Repeat(" ", width[i]-len([]rune(cell))+2))
		}
		return strings.TrimRight(b.String(), " ")
	}
	out := app.Out
	if app.Color && app.OutTTY {
		fmt.Fprintln(out, "\x1b[2m"+line(header)+"\x1b[0m")
	} else {
		fmt.Fprintln(out, line(header))
	}
	for _, row := range rows {
		fmt.Fprintln(out, line(row))
	}
}

// ask reads one line a person types; "" at the end of input.
func (app *App) ask(prompt string) string {
	fmt.Fprint(app.Err, prompt)
	line, _ := bufio.NewReader(app.In).ReadString('\n')
	return strings.TrimSpace(line)
}

// --- arguments ------------------------------------------------------------------------------------------------------

// parsed is a command's arguments: its positionals in order and its flags.
type parsed struct {
	pos   []string
	flags map[string]string
}

func (p parsed) has(name string) bool { _, ok := p.flags[name]; return ok }

// parseArgs sorts a command's arguments. `spec` names each flag and whether it takes a value. Flags and
// positionals mix freely; `--` ends the flags.
func parseArgs(argv []string, spec map[string]bool) (parsed, error) {
	out := parsed{flags: map[string]string{}}
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		if a == "--" {
			out.pos = append(out.pos, argv[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "--") || len(a) < 3 {
			out.pos = append(out.pos, a)
			continue
		}
		name, value, inline := strings.Cut(a[2:], "=")
		takes, known := spec[name]
		if !known {
			return out, usagef("Unknown option --%s.%s", name, didYouMean(name, spec))
		}
		if !takes {
			if inline {
				return out, usagef("--%s takes no value.", name)
			}
			out.flags[name] = "true"
			continue
		}
		if !inline {
			if i+1 >= len(argv) {
				return out, usagef("--%s needs a value.", name)
			}
			i++
			value = argv[i]
		}
		out.flags[name] = value
	}
	return out, nil
}

func didYouMean(name string, spec map[string]bool) string {
	names := make([]string, 0, len(spec))
	for n := range spec {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if strings.HasPrefix(n, name) || strings.HasPrefix(name, n) || distance(n, name) <= 2 {
			return " Did you mean --" + n + "?"
		}
	}
	return ""
}

// distance counts the letters to add, drop or change to turn one word into the other.
func distance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

func positiveInt(flag, value string) (int, error) {
	n := 0
	for _, c := range value {
		if c < '0' || c > '9' || n > 1_000_000_000 {
			return 0, usagef("--%s takes a whole number, 1 or more.", flag)
		}
		n = n*10 + int(c-'0')
	}
	if value == "" || n < 1 {
		return 0, usagef("--%s takes a whole number, 1 or more.", flag)
	}
	return n, nil
}

// --- small things ---------------------------------------------------------------------------------------------------

// group writes a number with its thousands apart: 12,345.
func group(n float64) string {
	s := fmt.Sprintf("%.2f", n)
	whole, frac, _ := strings.Cut(s, ".")
	frac = strings.TrimRight(frac, "0")
	neg := strings.HasPrefix(whole, "-")
	whole = strings.TrimPrefix(whole, "-")
	var b strings.Builder
	for i, c := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	out := b.String()
	if frac != "" {
		out += "." + frac
	}
	if neg {
		out = "-" + out
	}
	return out
}

func plural(n float64, word string) string {
	if n == 1 {
		return group(n) + " " + word
	}
	return group(n) + " " + word + "s"
}

// seconds writes a duration as a person reads it: 0.8 s, 12 s.
func seconds(d time.Duration) string {
	if d < 10*time.Second {
		return fmt.Sprintf("%.1f s", d.Seconds())
	}
	return fmt.Sprintf("%.0f s", d.Seconds())
}

// lobstrDir is where the command keeps its own files: $HOME/.lobstr, or $LOBSTR_HOME.
func (app *App) lobstrDir() string {
	if dir := app.Env("LOBSTR_HOME"); dir != "" {
		return dir
	}
	return filepath.Join(app.Home, ".lobstr")
}
