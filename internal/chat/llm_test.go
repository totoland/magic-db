package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// fakeMCP is a stand-in for internal/mcpserver with one tool, so the tool loop is exercised
// end to end (spec -> call -> result) without a database.
func fakeMCP(t *testing.T) *server.MCPServer {
	t.Helper()
	s := server.NewMCPServer("sqlmcp-test", "1.0.0", server.WithToolCapabilities(false))
	s.AddTool(mcp.NewTool("list_tables",
		mcp.WithDescription("List tables on a connection."),
		mcp.WithString("connection_id", mcp.Required()),
	), func(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		id, _ := req.RequireString("connection_id")
		return mcp.NewToolResultText("tables on " + id + ": users, orders"), nil
	})
	return s
}

// sseServer replies to successive POSTs with successive canned SSE bodies, recording each
// request body so the test can assert what the tool loop sent back.
type sseServer struct {
	bodies   []string
	ctype    string
	requests []map[string]any
	headers  []http.Header
}

func (f *sseServer) start(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Errorf("request %d is not JSON: %v", len(f.requests), err)
		}
		f.requests = append(f.requests, in)
		f.headers = append(f.headers, r.Header.Clone())
		i := len(f.requests) - 1
		if i >= len(f.bodies) {
			t.Errorf("unexpected request %d: %v", i+1, in)
			http.Error(w, "too many rounds", 500)
			return
		}
		ct := f.ctype
		if ct == "" {
			ct = "text/event-stream"
		}
		w.Header().Set("Content-Type", ct)
		_, _ = w.Write([]byte(f.bodies[i]))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func collect(events *[]Event) func(Event) {
	return func(e Event) { *events = append(*events, e) }
}

func runTurn(t *testing.T, c Config, hist, prompt string) (string, []Event, error) {
	t.Helper()
	var events []Event
	out, err := ModelTurn(context.Background(), c, fakeMCP(t), hist, prompt, collect(&events))
	return out, events, err
}

func textOf(events []Event) string {
	var sb strings.Builder
	for _, e := range events {
		if e.Type == "text" {
			sb.WriteString(e.Text)
		}
	}
	return sb.String()
}

func TestOpenAITurnRunsToolsAndKeepsHistory(t *testing.T) {
	fake := &sseServer{bodies: []string{
		// Arguments arrive split across deltas, and the id only on the first one.
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"list_tables","arguments":"{\"connect"}}]}}]}` + "\n\n" +
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"ion_id\":\"c1\"}"}}]}}]}` + "\n\n" +
			"data: [DONE]\n\n",
		`data: {"choices":[{"delta":{"content":"Tables: "}}]}` + "\n\n" +
			`data: {"choices":[{"delta":{"content":"users, orders"}}]}` + "\n\n" +
			"data: [DONE]\n\n",
	}}
	srv := fake.start(t)

	cfg := Config{Transport: TransportOpenAI, OpenAI: Provider{BaseURL: srv.URL, APIKey: "sk-test", Model: "gpt-test"}}
	hist, events, err := runTurn(t, cfg, "", "which tables?")
	if err != nil {
		t.Fatal(err)
	}
	if got := textOf(events); got != "Tables: users, orders" {
		t.Errorf("streamed text = %q", got)
	}
	if len(fake.requests) != 2 {
		t.Fatalf("made %d requests, want 2 (tool round + answer)", len(fake.requests))
	}
	if auth := fake.headers[0].Get("Authorization"); auth != "Bearer sk-test" {
		t.Errorf("Authorization = %q", auth)
	}

	// The tool spec must come from the MCP server, not from a hand-written copy.
	tools, _ := json.Marshal(fake.requests[0]["tools"])
	if !strings.Contains(string(tools), `"name":"list_tables"`) || !strings.Contains(string(tools), `"connection_id"`) {
		t.Errorf("tools sent = %s", tools)
	}
	// The second round must carry the tool's real output back.
	second, _ := json.Marshal(fake.requests[1]["messages"])
	if !strings.Contains(string(second), "tables on c1: users, orders") {
		t.Errorf("tool result not fed back: %s", second)
	}
	if !strings.Contains(string(second), `"tool_call_id":"call_1"`) {
		t.Errorf("tool result not linked to the call: %s", second)
	}
	// The split deltas must reassemble into the exact arguments, not a mangled string.
	if !strings.Contains(string(second), `{\"connection_id\":\"c1\"}`) {
		t.Errorf("tool arguments not reassembled: %s", second)
	}

	var c convo
	if err := json.Unmarshal([]byte(hist), &c); err != nil {
		t.Fatal(err)
	}
	if c.Provider != TransportOpenAI {
		t.Errorf("history provider = %q", c.Provider)
	}
	// user, assistant(tool_calls), tool, assistant(answer)
	if len(c.Messages) != 4 {
		t.Fatalf("history has %d messages: %s", len(c.Messages), hist)
	}
	if r, _ := c.Messages[3]["role"].(string); r != "assistant" {
		t.Errorf("last history message is %q", r)
	}

	// A history written for another provider must not be replayed into this one.
	if got := loadConvo(hist, TransportAnthropic); got != nil {
		t.Errorf("anthropic reused an openai history: %v", got)
	}
}

func TestOpenAITurnWholeResponse(t *testing.T) {
	// Gateways that advertise OpenAI compatibility often ignore "stream".
	fake := &sseServer{
		ctype:  "application/json",
		bodies: []string{`{"choices":[{"message":{"content":"two tables"}}]}`},
	}
	srv := fake.start(t)
	cfg := Config{Transport: TransportOpenAI, OpenAI: Provider{BaseURL: srv.URL, APIKey: "sk-test", Model: "m"}}
	_, events, err := runTurn(t, cfg, "", "hi")
	if err != nil {
		t.Fatal(err)
	}
	if got := textOf(events); got != "two tables" {
		t.Errorf("text = %q", got)
	}
}

func TestAnthropicTurnRunsToolsAndKeepsHistory(t *testing.T) {
	fake := &sseServer{bodies: []string{
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"list_tables"}}` + "\n\n" +
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"connection_id\":\"c1\"}"}}` + "\n\n" +
			`data: {"type":"message_stop"}` + "\n\n",
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"users and orders"}}` + "\n\n" +
			`data: {"type":"message_stop"}` + "\n\n",
	}}
	srv := fake.start(t)

	cfg := Config{Transport: TransportAnthropic, Anthropic: Provider{BaseURL: srv.URL, APIKey: "sk-ant-test", Model: "claude-test"}}
	hist, events, err := runTurn(t, cfg, "", "which tables?")
	if err != nil {
		t.Fatal(err)
	}
	if got := textOf(events); got != "users and orders" {
		t.Errorf("streamed text = %q", got)
	}
	if len(fake.requests) != 2 {
		t.Fatalf("made %d requests, want 2", len(fake.requests))
	}
	if k := fake.headers[0].Get("x-api-key"); k != "sk-ant-test" {
		t.Errorf("x-api-key = %q", k)
	}
	if v := fake.headers[0].Get("anthropic-version"); v != anthropicVersion {
		t.Errorf("anthropic-version = %q", v)
	}
	if fake.requests[0]["system"] == nil {
		t.Error("system prompt missing; the model would not know its rules")
	}
	tools, _ := json.Marshal(fake.requests[0]["tools"])
	if !strings.Contains(string(tools), `"input_schema"`) || !strings.Contains(string(tools), `"list_tables"`) {
		t.Errorf("tools sent = %s", tools)
	}
	second, _ := json.Marshal(fake.requests[1]["messages"])
	if !strings.Contains(string(second), `"type":"tool_result"`) || !strings.Contains(string(second), "tables on c1") {
		t.Errorf("tool result not fed back: %s", second)
	}

	var c convo
	if err := json.Unmarshal([]byte(hist), &c); err != nil {
		t.Fatal(err)
	}
	if len(c.Messages) != 4 { // user, assistant(tool_use), user(tool_result), assistant(text)
		t.Fatalf("history has %d messages: %s", len(c.Messages), hist)
	}
}

// An endpoint error must surface the provider's own message, which is what tells the user
// whether the model, the key or the URL is wrong.
func TestProviderErrorSurfaced(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(404)
		_, _ = w.Write([]byte(`{"error":{"message":"The model ` + "`gpt-nope`" + ` does not exist","type":"invalid_request_error"}}`))
	}))
	defer srv.Close()
	cfg := Config{Transport: TransportOpenAI, OpenAI: Provider{BaseURL: srv.URL, APIKey: "sk", Model: "gpt-nope"}}
	_, _, err := runTurn(t, cfg, "", "hi")
	if err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("err = %v", err)
	}
}

func TestMissingKeyIsRefusedBeforeCalling(t *testing.T) {
	for _, transport := range []string{TransportOpenAI, TransportAnthropic} {
		cfg := Config{Transport: transport}
		if _, _, err := runTurn(t, cfg, "", "hi"); err == nil || !strings.Contains(err.Error(), "API key") {
			t.Errorf("%s: err = %v, want a message about the missing key", transport, err)
		}
	}
	// ...but a local endpoint needs none.
	if err := requireKey(Provider{BaseURL: "http://localhost:11434/v1", Model: "llama3"}, "OpenAI"); err != nil {
		t.Errorf("local endpoint rejected: %v", err)
	}
}

func TestEndpointFor(t *testing.T) {
	cases := []struct{ base, path, want string }{
		{"https://api.openai.com/v1", "/chat/completions", "https://api.openai.com/v1/chat/completions"},
		{"https://api.openai.com/v1/", "/chat/completions", "https://api.openai.com/v1/chat/completions"},
		{"https://api.anthropic.com", "/v1/messages", "https://api.anthropic.com/v1/messages"},
		{"https://api.anthropic.com/v1", "/v1/messages", "https://api.anthropic.com/v1/messages"},
		{"https://gw.example/anthropic/v1/messages", "/v1/messages", "https://gw.example/anthropic/v1/messages"},
		{"http://localhost:11434/v1", "/chat/completions", "http://localhost:11434/v1/chat/completions"},
		{"https://gw.example/openai", "/chat/completions", "https://gw.example/openai/chat/completions"},
	}
	for _, c := range cases {
		if got := endpointFor(c.base, c.path); got != c.want {
			t.Errorf("endpointFor(%q, %q) = %q, want %q", c.base, c.path, got, c.want)
		}
	}
}

func TestLocalEndpoint(t *testing.T) {
	for _, u := range []string{"http://localhost:11434/v1", "http://127.0.0.1:8000", "http://ollama.localhost"} {
		if !localEndpoint(u) {
			t.Errorf("%s should count as local", u)
		}
	}
	for _, u := range []string{"https://api.openai.com/v1", "https://localhost.example.com", ""} {
		if localEndpoint(u) {
			t.Errorf("%s must not count as local", u)
		}
	}
}

// Trimming must not leave a thread starting with tool results whose request was dropped:
// every one of these APIs rejects that.
func TestTrimHistoryStartsOnAPlainUserMessage(t *testing.T) {
	var msgs []map[string]any
	for i := 0; i < 15; i++ {
		msgs = append(msgs,
			map[string]any{"role": "user", "content": fmt.Sprintf("q%d", i)},
			map[string]any{"role": "assistant", "content": "", "tool_calls": []map[string]any{{"id": "t"}}},
			map[string]any{"role": "user", "content": []map[string]any{{"type": "tool_result", "tool_use_id": "t", "content": "out"}}},
			map[string]any{"role": "assistant", "content": "a"},
		)
	}
	got := trimHistory(TransportAnthropic, msgs)
	if len(got) > maxHistory {
		t.Fatalf("kept %d messages, limit is %d", len(got), maxHistory)
	}
	if !safeHistoryStart(TransportAnthropic, got[0]) {
		b, _ := json.Marshal(got[0])
		t.Fatalf("history starts on an unusable message: %s", b)
	}
	if r, _ := got[0]["role"].(string); r != "user" {
		t.Errorf("first role = %q", r)
	}
}

func TestTrimHistoryDirect(t *testing.T) {
	var msgs []map[string]any
	for i := 0; i < 30; i++ {
		msgs = append(msgs,
			map[string]any{"userInputMessage": map[string]any{"content": "q",
				"userInputMessageContext": map[string]any{"toolResults": []any{map[string]any{"toolUseId": "t"}}}}},
			map[string]any{"assistantResponseMessage": map[string]any{"content": "a"}},
		)
		msgs = append(msgs, map[string]any{"userInputMessage": map[string]any{"content": "plain"}})
	}
	got := trimHistory(TransportDirect, msgs)
	if len(got) == 0 || !safeHistoryStart(TransportDirect, got[0]) {
		t.Fatalf("direct history trimmed to an unusable start: %d messages", len(got))
	}
}

// Histories stored before the provider envelope existed were a bare array of Q messages.
func TestLoadConvoLegacyDirectArray(t *testing.T) {
	legacy := `[{"userInputMessage":{"content":"hi"}}]`
	if got := loadConvo(legacy, TransportDirect); len(got) != 1 {
		t.Errorf("legacy direct history not read: %v", got)
	}
	if got := loadConvo(legacy, TransportOpenAI); got != nil {
		t.Errorf("legacy direct history leaked into openai: %v", got)
	}
	if got := loadConvo("", TransportOpenAI); got != nil {
		t.Errorf("empty history = %v", got)
	}
}

func TestProviderStatus(t *testing.T) {
	st := ProviderStatus(Config{Transport: TransportAnthropic})
	if st.Ready || !strings.Contains(st.Problem, "API key") {
		t.Errorf("no key should not be ready: %+v", st)
	}
	st = ProviderStatus(Config{Transport: TransportOpenAI, OpenAI: Provider{BaseURL: "http://localhost:11434/v1", Model: "llama3"}})
	if !st.Ready {
		t.Errorf("a local endpoint needs no key: %+v", st)
	}
	st = ProviderStatus(Config{Transport: TransportOpenAI, OpenAI: Provider{APIKey: "sk"}})
	if !st.Ready || st.Version != DefaultOpenAIModel || st.Binary != DefaultOpenAIBaseURL+"/chat/completions" {
		t.Errorf("defaults not applied: %+v", st)
	}
}
