package chat

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

func TestParserV3Envelope(t *testing.T) {
	var events []Event
	p := &parser{emit: Drain(&events)}
	for _, l := range []string{
		`{"type":"runStarted","data":{"payloadSchema":"acp","engine":"v3"}}`,
		`{"type":"sessionUpdate","data":{"sessionId":"sess_1","update":{"sessionUpdate":"session_info_update","_meta":{"kiro":{"displayError":{"message":"MCP server \"datadog\" requires authorization.","errorType":"mcp_connection"}}}}}}`,
		`{"type":"sessionUpdate","data":{"sessionId":"sess_1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"p"},"_meta":{"kiro":{"replayId":"x"}}}}}`,
		`{"type":"sessionUpdate","data":{"sessionId":"sess_1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"ong"}}}}`,
		`{"type":"runFinished","data":{"sessionId":"sess_1","status":"success","stopReason":"end_turn","finalText":"pong","finalTextTruncated":false}}`,
	} {
		p.line(l)
	}
	var text, logs string
	sessions := 0
	for _, e := range events {
		switch e.Type {
		case "text":
			text += e.Text
		case "log":
			logs += e.Text
		case "session":
			sessions++
		case "error":
			t.Errorf("unexpected error event: %+v", e)
		}
	}
	if text != "pong" {
		t.Errorf("text=%q (finalText must not duplicate streamed chunks)", text)
	}
	if !strings.Contains(logs, "datadog") {
		t.Errorf("displayError not surfaced: %q", logs)
	}
	if sessions == 0 {
		t.Error("session id not harvested from V3 envelope")
	}
	// finalText fallback when nothing streamed
	events = nil
	p = &parser{emit: Drain(&events)}
	p.line(`{"type":"runFinished","data":{"status":"success","finalText":"only final"}}`)
	if len(events) == 0 || events[len(events)-1].Type != "text" || events[len(events)-1].Text != "only final" {
		t.Errorf("finalText fallback: %+v", events)
	}
	if !isNoiseLine("[ERROR] (node:1) ExperimentalWarning: SQLite is an experimental feature") || !isNoiseLine("[INFO] kas.server.starting") || isNoiseLine("Error: agent not found") {
		t.Error("noise filter")
	}
}

func TestIsAllowedTool(t *testing.T) {
	allowed := []string{
		"sqlmcp___execute_sql", "@sqlmcp/list_tables", "mcp_sqlmcp_describe_table",
		"Running: @sqlmcp/list_connections", // Kiro V3 titles its calls like this
		"Calling sqlmcp___query_history", "query_history", "disclose_context", "todo_list", "",
	}
	for _, ok := range allowed {
		if !IsAllowedTool(ok) {
			t.Errorf("%q should be allowed", ok)
		}
	}
	blocked := []string{
		"mcp_mssql_get_table_data", "@mssql/get_table_structure", "Running: @datadog/search_logs",
		"execute_bash", "Running: execute_bash", "fs_write", "web_fetch", "kiro_powers",
	}
	for _, bad := range blocked {
		if IsAllowedTool(bad) {
			t.Errorf("%q must be blocked", bad)
		}
	}
}

func TestSandboxGuards(t *testing.T) {
	// foreign tool call aborts
	var reason string
	p := &parser{emit: func(Event) {}, abort: func(r string) { reason = r }}
	p.line(`{"type":"sessionUpdate","data":{"sessionId":"s","update":{"sessionUpdate":"tool_call","toolCallId":"t","title":"Running: mcp_mssql_get_table_data","status":"pending"}}}`)
	if !strings.Contains(reason, "mcp_mssql_get_table_data") {
		t.Errorf("foreign tool not aborted: %q", reason)
	}
	// mode list without our agent aborts
	reason = ""
	p = &parser{emit: func(Event) {}, abort: func(r string) { reason = r }}
	p.line(`{"type":"sessionUpdate","data":{"sessionId":"s","update":{"sessionUpdate":"config_option_update","configOptions":[{"id":"mode","currentValue":"vibe","options":[{"value":"vibe"},{"value":"spec"}]}]}}}`)
	if !strings.Contains(reason, "not running the sqlmcp agent") {
		t.Errorf("default-agent fallback not detected: %q", reason)
	}
	// mode list with our agent is fine
	reason = ""
	p = &parser{emit: func(Event) {}, abort: func(r string) { reason = r }}
	p.line(`{"type":"sessionUpdate","data":{"sessionId":"s","update":{"sessionUpdate":"config_option_update","configOptions":[{"id":"mode","currentValue":"vibe","options":[{"value":"vibe"},{"value":"sqlmcp"}]}]}}}`)
	if reason != "" {
		t.Errorf("unexpected abort: %q", reason)
	}
	if !isAgentFallbackLine(`[warn] agent "sqlmcp" needs upgrading for this agent engine, using "default" — run /upgrade-agent`) || isAgentFallbackLine("[INFO] MCP subsystem initialized") {
		t.Error("fallback line detection")
	}
}

func TestTurnAbortsOnFallback(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "kiro-cli")
	script := `#!/bin/sh
echo '[warn] agent "sqlmcp" needs upgrading for this agent engine, using "default"' >&2
sleep 0.2
echo '{"type":"sessionUpdate","data":{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"I can run bash now"}}}}'
sleep 5
`
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	c := Config{Binary: fake, AgentDir: dir, MCPCommand: "/bin/true", WorkDir: dir}
	var events []Event
	start := time.Now()
	if err := Turn(context.Background(), c, "", "hi", Drain(&events)); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 4*time.Second {
		t.Error("process was not killed promptly")
	}
	last := events[len(events)-1]
	if last.Type != "error" || !strings.Contains(last.Text, "Sandbox check failed") {
		t.Errorf("expected sandbox error, got %+v", last)
	}
}

func TestSilentFailureExplains(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "kiro-cli")
	// Exits 1 printing only routine noise, like a rejected API key does.
	_ = os.WriteFile(fake, []byte("#!/bin/sh\necho '[INFO] kas.server.starting' >&2\necho '[ERROR] (node:1) ExperimentalWarning: SQLite is experimental' >&2\nexit 1\n"), 0o755)
	var events []Event
	if err := Turn(context.Background(), Config{Binary: fake, AgentDir: dir, MCPCommand: "/bin/true", WorkDir: dir}, "", "hi", Drain(&events)); err != nil {
		t.Fatal(err)
	}
	last := events[len(events)-1]
	if last.Type != "error" || !strings.Contains(last.Text, "API key was rejected") || !strings.Contains(last.Text, "Last output:") {
		t.Errorf("unhelpful error: %+v", last)
	}
}

func TestLooksLikeAPIKey(t *testing.T) {
	for _, ok := range []string{"", "ksk_abcdefghijklmnop"} {
		if !LooksLikeAPIKey(ok) {
			t.Errorf("%q should pass", ok)
		}
	}
	for _, bad := range []string{"ksk_secret_1", "secret", "sk-1234567890abcdef"} {
		if LooksLikeAPIKey(bad) {
			t.Errorf("%q should fail", bad)
		}
	}
}

func TestIdleWatchdogStopsSilentTurn(t *testing.T) {
	// Shrink the thresholds for the test.
	oldN, oldA := IdleNotice, IdleAbort
	t.Cleanup(func() { setIdle(oldN, oldA) })
	setIdle(300*time.Millisecond, 6*time.Second)

	dir := t.TempDir()
	fake := filepath.Join(dir, "kiro-cli")
	// Connects, emits one event, then goes silent forever.
	_ = os.WriteFile(fake, []byte("#!/bin/sh\nprintf '%s\\n' '{\"type\":\"sessionUpdate\",\"data\":{\"sessionId\":\"s1\",\"update\":{\"sessionUpdate\":\"agent_thought_chunk\",\"content\":{\"type\":\"text\",\"text\":\"hm\"}}}}'\nsleep 120\n"), 0o755)
	var events []Event
	start := time.Now()
	if err := Turn(context.Background(), Config{Binary: fake, AgentDir: dir, MCPCommand: "/bin/true", WorkDir: dir}, "", "hi", Drain(&events)); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Fatalf("watchdog did not fire promptly (%s)", d)
	}
	var sawNotice bool
	for _, e := range events {
		if e.Type == "log" && strings.Contains(e.Text, "still waiting") {
			sawNotice = true
		}
	}
	last := events[len(events)-1]
	if !sawNotice {
		t.Error("expected a 'still waiting' notice before giving up")
	}
	if last.Type != "error" || !strings.Contains(last.Text, "stopped responding") {
		t.Errorf("expected an explanatory error, got %+v", last)
	}
}

func TestSanitizeExtraDropsDuplicateFlags(t *testing.T) {
	cases := map[string][]string{
		// what the user actually had saved
		"kiro-cli chat --no-interactive":                       nil,
		"kiro-cli chat --no-interactive --v3":                  {"--v3"},
		"kiro-cli --v3":                                        {"--v3"},
		"kiro-cli --agent other --model x --v3":                {"--v3"},
		"kiro-cli --output-format=text --trust-all-tools --v3": {"--v3"},
		"kiro-cli --agent-engine v3 --effort high":             {"--agent-engine", "v3", "--effort", "high"},
	}
	for in, want := range cases {
		_, extra := Config{Binary: in}.command()
		got := sanitizeExtra(extra)
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

func TestModelPlaceholdersIgnored(t *testing.T) {
	for _, m := range []string{"", " ", "auto", "Default", "(default)"} {
		if got := (Config{Model: m}).modelFlag(); got != "" {
			t.Errorf("model %q should be ignored, got %q", m, got)
		}
		if BuildAgent(Config{Model: m}).Model != nil {
			t.Errorf("agent model should be null for %q", m)
		}
	}
	if (Config{Model: "claude-sonnet-4"}).modelFlag() != "claude-sonnet-4" {
		t.Error("a real model name must be kept")
	}
}

func TestSplitCommand(t *testing.T) {
	cases := map[string][]string{
		"":                                    nil,
		"kiro-cli":                            {"kiro-cli"},
		"kiro-cli --v3":                       {"kiro-cli", "--v3"},
		`"/Applications/Kiro CLI.app/k" --v3`: {"/Applications/Kiro CLI.app/k", "--v3"},
		"  kiro-cli   --agent-engine v3 ":     {"kiro-cli", "--agent-engine", "v3"},
	}
	for in, want := range cases {
		got := splitCommand(in)
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("%q -> %q want %q", in, got, want)
		}
	}
	bin, extra := Config{Binary: "kiro-cli --v3"}.command()
	if bin != "kiro-cli" || len(extra) != 1 || extra[0] != "--v3" {
		t.Errorf("command()=%q %q", bin, extra)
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
	if af["includeMcpJson"] != false {
		t.Errorf("must not include user mcp.json: %v", af)
	}
	for _, forbidden := range []string{"useLegacyMcpJson", "includePowers"} {
		if _, ok := af[forbidden]; ok {
			t.Errorf("%s must not be written: Kiro rejects duplicate/unknown fields and falls back to the default agent", forbidden)
		}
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
	c := Config{Binary: fake + " --v3", APIKey: "ksk_test", AgentDir: dir, MCPCommand: "/bin/true", WorkDir: dir}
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
	if !strings.Contains(logs, "--v3") {
		t.Errorf("extra flag from Binary not passed: %s", logs)
	}
	if n := strings.Count(logs, "--no-interactive"); n != 1 {
		t.Errorf("--no-interactive passed %d times: %s", n, logs)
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
