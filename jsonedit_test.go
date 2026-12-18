package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestEditJSONFileKeepsTheRest(t *testing.T) {
	file := filepath.Join(t.TempDir(), "nested", "mcp.json")
	server := map[string]any{"url": "https://api.lobstr.io/v2/mcp"}
	// A file that is not there is made.
	changed, err := editJSONFile(file, []string{"mcpServers", "lobstr-io"}, server)
	must(t, err)
	raw, _ := os.ReadFile(file)
	if want := "{\n  \"mcpServers\": {\n    \"lobstr-io\": {\n      \"url\": \"https://api.lobstr.io/v2/mcp\"\n    }\n  }\n}\n"; !changed || string(raw) != want {
		t.Errorf("made %v:\n%s", changed, raw)
	}
	// Another program's keys stay, in their order, with the file's own indentation and its numbers as written.
	before := "{\n\t\"zeta\": 1.50,\n\t\"mcpServers\": {\n\t\t\"other\": {\n\t\t\t\"command\": \"npx\",\n\t\t\t\"args\": [\n\t\t\t\t\"-y\",\n\t\t\t\t\"x\"\n\t\t\t]\n\t\t}\n\t},\n\t\"alpha\": {}\n}\n"
	must(t, os.WriteFile(file, []byte(before), 0o644))
	must(t, os.Chmod(file, 0o644))
	changed, err = editJSONFile(file, []string{"mcpServers", "lobstr-io"}, server)
	must(t, err)
	raw, _ = os.ReadFile(file)
	want := "{\n\t\"zeta\": 1.50,\n\t\"mcpServers\": {\n\t\t\"other\": {\n\t\t\t\"command\": \"npx\",\n\t\t\t\"args\": [\n\t\t\t\t\"-y\",\n\t\t\t\t\"x\"\n\t\t\t]\n\t\t},\n\t\t\"lobstr-io\": {\n\t\t\t\"url\": \"https://api.lobstr.io/v2/mcp\"\n\t\t}\n\t},\n\t\"alpha\": {}\n}\n"
	if !changed || string(raw) != want {
		t.Errorf("edited %v:\n%s", changed, raw)
	}
	if info, _ := os.Stat(file); info.Mode().Perm() != 0o644 {
		t.Errorf("the file's mode changed: %v", info.Mode().Perm())
	}
	// Said twice, written once.
	if changed, err = editJSONFile(file, []string{"mcpServers", "lobstr-io"}, server); err != nil || changed {
		t.Errorf("the same value again: changed %v, %v", changed, err)
	}
	if got := readJSONPath(file, []string{"mcpServers", "lobstr-io", "url"}).text(); got != "https://api.lobstr.io/v2/mcp" {
		t.Errorf("read back %q", got)
	}
}

func TestEditJSONFileLeavesCommentsAlone(t *testing.T) {
	file := filepath.Join(t.TempDir(), "settings.json")
	before := "{\n  // my servers\n  \"mcpServers\": {},\n}\n"
	must(t, os.WriteFile(file, []byte(before), 0o600))
	if _, err := editJSONFile(file, []string{"mcpServers", "lobstr-io"}, map[string]any{"url": "u"}); !errors.Is(err, errNotPlainJSON) {
		t.Errorf("want errNotPlainJSON, got %v", err)
	}
	if raw, _ := os.ReadFile(file); string(raw) != before {
		t.Errorf("the file was touched:\n%s", raw)
	}
}
