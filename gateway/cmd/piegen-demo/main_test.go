package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Claude Desktop's config holds much more than MCP servers; adding ours must
// keep all of it, numbers and all.
func TestWriteDesktopConfigKeepsEverythingElse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "claude_desktop_config.json")
	old := `{"mcpServers":{"other":{"command":"x"}},"big":12345678901234567890,"ratio":0.1,"html":"<b>&</b>","nested":{"list":[1,2,3]}}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := writeDesktopConfig(path, map[string]any{"command": "node", "args": []string{"index.js"}})
	if err != nil || got != path {
		t.Fatalf("%s %v", got, err)
	}
	b, _ := os.ReadFile(path)
	for _, want := range []string{"12345678901234567890", "0.1", `"<b>&</b>"`, `"other"`, `"piegen"`, `"list": [`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("lost %s:\n%s", want, b)
		}
	}
	var cfg struct{ MCPServers map[string]json.RawMessage }
	if err := json.Unmarshal(b, &cfg); err != nil || len(cfg.MCPServers) != 2 {
		t.Fatalf("servers %v %v", cfg.MCPServers, err)
	}
	if bak, _ := os.ReadFile(path + ".bak"); string(bak) != old {
		t.Fatalf("backup %s", bak)
	}

	// Running it again replaces our entry and nothing else.
	if _, err := writeDesktopConfig(path, map[string]any{"command": "node2"}); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(path)
	if !strings.Contains(string(b), `"node2"`) || strings.Contains(string(b), `"index.js"`) || !strings.Contains(string(b), `"other"`) {
		t.Fatalf("second write:\n%s", b)
	}
}
