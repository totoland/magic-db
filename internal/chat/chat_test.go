package chat

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParserACP(t *testing.T) {
	var events []Event
	p := &parser{emit: Drain(&events)}
	lines := []string{
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"abc-123","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Hello "}}}}`,
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"abc-123","update":{"sessionUpdate":"tool_call","toolCallId":"t1","title":"sqlmcp___execute_sql","kind":"other","status":"pending","rawInput":{"connection_id":"cnn_1","sql":"SELECT 1"}}}}`,
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"abc-123","update":{"sessionUpdate":"tool_call_update","toolCallId":"t1","status":"completed","content":[{"type":"content","content":{"type":"text","text":"{\"rows\":[]}"}}]}}}`,
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"abc-123","update":{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"thinking"}}}}`,
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"abc-123","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"world"}}}}`,
		`{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"ignored"}}`,
		`plain fallback line`,
		`{"jsonrpc":"2.0","id":1,"result":{"stopReason":"end_turn","sessionId":"abc-123"}}`,
	}
	for _, l := range lines {
		p.line(l)
	}
	var text strings.Builder
	var sessions, tools, results, thoughts int
	for _, e := range events {
		switch e.Type {
		case "text":
			text.WriteString(e.Text)
		case "session":
			sessions++
			if e.SessionID != "abc-123" {
				t.Errorf("session id %q", e.SessionID)
			}
		case "tool_call":
			tools++
			if e.Title != "sqlmcp___execute_sql" || e.Input.(map[string]any)["sql"] != "SELECT 1" {
				t.Errorf("tool_call=%+v", e)
			}
		case "tool_result":
			results++
			if e.Status != "completed" || e.Title != "sqlmcp___execute_sql" || e.Output != `{"rows":[]}` {
				t.Errorf("tool_result=%+v", e)
			}
		case "thought":
			thoughts++
		}
	}
	if got := text.String(); got != "Hello world"+"plain fallback line\n" && got != "Hello plain fallback line\nworld" {
		// order: Hello, tool, result, thought, world, plain
		if !strings.Contains(got, "Hello ") || !strings.Contains(got, "world") || !strings.Contains(got, "plain fallback line") {
			t.Errorf("text=%q", got)
		}
	}
	if sessions == 0 || tools != 1 || results != 1 || thoughts != 1 {
		t.Errorf("sessions=%d tools=%d results=%d thoughts=%d", sessions, tools, results, thoughts)
	}
	if !p.sawText {
		t.Error("sawText should be set")
	}
}

func TestStripANSI(t *testing.T) {
	in := "\x1b[?25l\x1b[32mhello\x1b[0m\r world\x1b[K"
	if got := stripANSI(in); got != "hello world" {
		t.Errorf("got %q", got)
	}
}

func TestEnsureAgentAndBuild(t *testing.T) {
	dir := t.TempDir()
	c := Config{AgentDir: dir, MCPCommand: "/opt/sqlmcp", MCPArgs: []string{"--mcp", "-data", "/x"}, Model: "claude-sonnet-4"}
	path, err := EnsureAgent(c)
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join(dir, "sqlmcp.json") {
		t.Errorf("path=%s", path)
	}
	data, _ := os.ReadFile(path)
	var af map[string]any
	if err := json.Unmarshal(data, &af); err != nil {
		t.Fatal(err)
	}
	tools, _ := af["tools"].([]any)
	allowed, _ := af["allowedTools"].([]any)
	if len(tools) != 1 || tools[0] != "@sqlmcp" || len(allowed) != 1 || allowed[0] != "@sqlmcp" {
		t.Errorf("tools=%v allowed=%v", tools, allowed)
	}
	if af["useLegacyMcpJson"] != false || af["includeMcpJson"] != false {
		t.Errorf("must not include user mcp.json: %v", af)
	}
	srv := af["mcpServers"].(map[string]any)["sqlmcp"].(map[string]any)
	if srv["command"] != "/opt/sqlmcp" || len(srv["args"].([]any)) != 3 {
		t.Errorf("mcp server=%v", srv)
	}
	if af["model"] != "claude-sonnet-4" {
		t.Errorf("model=%v", af["model"])
	}
	// idempotent
	st1, _ := os.Stat(path)
	if _, err := EnsureAgent(c); err != nil {
		t.Fatal(err)
	}
	st2, _ := os.Stat(path)
	if !st1.ModTime().Equal(st2.ModTime()) {
		t.Error("unchanged agent should not be rewritten")
	}
	// changing the binary path rewrites
	c.MCPCommand = "/opt/other"
	_, _ = EnsureAgent(c)
	data, _ = os.ReadFile(path)
	if !strings.Contains(string(data), "/opt/other") {
		t.Error("agent should follow config changes")
	}
}

// TestTurnWithFakeCLI drives Turn against a shell script standing in for kiro-cli.
func TestTurnWithFakeCLI(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "kiro-cli")
	script := `#!/bin/sh
# echo args for inspection, then emit ACP lines
echo "ARGS: $*" >&2
[ -n "$KIRO_API_KEY" ] && echo "KEY: set" >&2
cat <<'EOF'
{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-9","update":{"sessionUpdate":"tool_call","toolCallId":"a","title":"sqlmcp___list_tables","status":"pending","rawInput":{"connection_id":"c1"}}}}
{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-9","update":{"sessionUpdate":"tool_call_update","toolCallId":"a","status":"completed","rawOutput":"[{\"name\":\"users\"}]"}}}
{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-9","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"There is one table: users."}}}}
EOF
`
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	c := Config{Binary: fake, APIKey: "ksk_test", AgentDir: dir, MCPCommand: "/bin/true", WorkDir: dir}
	var events []Event
	if err := Turn(context.Background(), c, "prev-1", "what tables?", Drain(&events)); err != nil {
		t.Fatal(err)
	}
	var kinds []string
	var logs, text string
	for _, e := range events {
		kinds = append(kinds, e.Type)
		if e.Type == "log" {
			logs += e.Text + "\n"
		}
		if e.Type == "text" {
			text += e.Text
		}
	}
	if !strings.Contains(logs, "--agent sqlmcp") || !strings.Contains(logs, "--resume-id prev-1") || !strings.Contains(logs, "--output-format stream-json") || !strings.Contains(logs, "--trust-tools=@sqlmcp") {
		t.Errorf("args not passed: %s", logs)
	}
	if !strings.Contains(logs, "KEY: set") {
		t.Errorf("KIRO_API_KEY not exported: %s", logs)
	}
	if text != "There is one table: users." {
		t.Errorf("text=%q", text)
	}
	if kinds[len(kinds)-1] != "done" {
		t.Errorf("last event %v", kinds)
	}
	if _, err := os.Stat(filepath.Join(dir, "sqlmcp.json")); err != nil {
		t.Error("agent file should have been written")
	}

	// failing CLI with no text -> error event
	_ = os.WriteFile(fake, []byte("#!/bin/sh\necho 'You are not logged in, please log in with kiro-cli login' >&2\nexit 1\n"), 0o755)
	events = nil
	if err := Turn(context.Background(), c, "", "hi", Drain(&events)); err != nil {
		t.Fatal(err)
	}
	last := events[len(events)-1]
	if last.Type != "error" || !strings.Contains(last.Text, "not logged in") || last.ExitCode != 1 {
		t.Errorf("last=%+v", last)
	}
}
