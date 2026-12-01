package chat

// OpenAI- and Anthropic-compatible transports.
//
// Both speak their vendor's wire format but take an overridable base URL and model, so the
// assistant can run against api.openai.com / api.anthropic.com, a gateway (Azure OpenAI,
// OpenRouter, LiteLLM, Bedrock proxies) or something local like Ollama or vLLM. Only the
// endpoint, key and model differ; the tool loop, the sandbox and the streamed Events are the
// same as the Kiro transports, because the tools come from this app's own MCP server running
// in-process.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// Transport ids stored in KeyTransport.
const (
	TransportCLI       = "cli"
	TransportDirect    = "direct"
	TransportOpenAI    = "openai"
	TransportAnthropic = "anthropic"
)

// Defaults for the provider transports. Every one of them is overridable in Settings > AI,
// which is the point: the same code talks to a vendor or to a local gateway.
const (
	DefaultOpenAIBaseURL    = "https://api.openai.com/v1"
	DefaultOpenAIModel      = "gpt-4o"
	DefaultAnthropicBaseURL = "https://api.anthropic.com"
	DefaultAnthropicModel   = "claude-sonnet-4-5"
	anthropicVersion        = "2023-06-01"
	maxOutputTokens         = 4096
	maxHistory              = 40 // messages kept per thread
)

// Provider is one OpenAI- or Anthropic-compatible endpoint.
type Provider struct {
	BaseURL string
	APIKey  string
	Model   string
}

// withDefaults fills in the vendor defaults for whatever the user left blank.
func (p Provider) withDefaults(baseURL, model string) Provider {
	p.BaseURL = strings.TrimSpace(p.BaseURL)
	p.Model = strings.TrimSpace(p.Model)
	p.APIKey = strings.TrimSpace(p.APIKey)
	if p.BaseURL == "" {
		p.BaseURL = baseURL
	}
	if p.Model == "" {
		p.Model = model
	}
	return p
}

// transport is the selected transport id, normalized: anything unknown means the CLI.
func (c Config) transport() string {
	switch t := strings.ToLower(strings.TrimSpace(c.Transport)); t {
	case TransportDirect, TransportOpenAI, TransportAnthropic:
		return t
	default:
		return TransportCLI
	}
}

// UseCLI reports whether turns spawn kiro-cli (the default).
func (c Config) UseCLI() bool { return c.transport() == TransportCLI }

// provider returns the resolved settings for the selected provider transport.
func (c Config) provider() (Provider, bool) {
	switch c.transport() {
	case TransportOpenAI:
		return c.OpenAI.withDefaults(DefaultOpenAIBaseURL, DefaultOpenAIModel), true
	case TransportAnthropic:
		return c.Anthropic.withDefaults(DefaultAnthropicBaseURL, DefaultAnthropicModel), true
	}
	return Provider{}, false
}

// ---- tools ----

// toolSet is an in-process MCP client over this app's own server plus its tool list. The
// model never sees anything else, so there is nothing to sandbox at runtime.
type toolSet struct {
	cli   *client.Client
	tools []mcp.Tool
}

func openToolSet(ctx context.Context, mcpServer *server.MCPServer) (*toolSet, error) {
	cli, err := client.NewInProcessClient(mcpServer)
	if err != nil {
		return nil, fmt.Errorf("in-process MCP client: %w", err)
	}
	if err := cli.Start(ctx); err != nil {
		cli.Close()
		return nil, err
	}
	var initReq mcp.InitializeRequest
	initReq.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	initReq.Params.ClientInfo = mcp.Implementation{Name: "sqlmcp-chat", Version: "1.0.0"}
	if _, err := cli.Initialize(ctx, initReq); err != nil {
		cli.Close()
		return nil, err
	}
	listed, err := cli.ListTools(ctx, mcp.ListToolsRequest{})
	if err != nil {
		cli.Close()
		return nil, err
	}
	return &toolSet{cli: cli, tools: listed.Tools}, nil
}

func (t *toolSet) Close() {
	if t != nil && t.cli != nil {
		t.cli.Close()
	}
}

// schema returns a tool's JSON Schema as a plain map, never nil.
func schemaOf(t mcp.Tool) map[string]any {
	b, err := json.Marshal(t.InputSchema)
	if err != nil {
		return map[string]any{"type": "object"}
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil || m == nil {
		return map[string]any{"type": "object"}
	}
	return m
}

// call runs one tool and returns its text output plus "success" or "error".
func (t *toolSet) call(ctx context.Context, name string, args map[string]any) (string, string) {
	return callMCPTool(ctx, t.cli, name, args)
}

// run executes every call the model asked for, emitting the UI events around each one.
func (t *toolSet) run(ctx context.Context, calls []*toolCall, emit func(Event), each func(tc *toolCall, out, status string)) {
	for _, tc := range calls {
		args := parseToolInput(tc.Input.String())
		emit(Event{Type: "tool_call", ToolID: tc.ID, Title: tc.Name, Status: "in_progress", Input: args})
		out, status := t.call(ctx, tc.Name, args)
		emit(Event{Type: "tool_result", ToolID: tc.ID, Title: tc.Name, Status: status, Output: out})
		each(tc, out, status)
	}
}

// ---- stored history ----

// convo is how a thread's history is persisted. The wire formats differ per provider, so the
// provider is recorded with it and a history written by another one is discarded rather than
// replayed into an endpoint that would reject it.
type convo struct {
	Provider string           `json:"provider"`
	Messages []map[string]any `json:"messages"`
}

func loadConvo(histJSON, provider string) []map[string]any {
	s := strings.TrimSpace(histJSON)
	if s == "" {
		return nil
	}
	var c convo
	if json.Unmarshal([]byte(s), &c) == nil && c.Messages != nil {
		if c.Provider != provider {
			return nil
		}
		return c.Messages
	}
	var legacy []map[string]any // direct histories written before the envelope existed
	if provider == TransportDirect && json.Unmarshal([]byte(s), &legacy) == nil {
		return legacy
	}
	return nil
}

func saveConvo(provider string, msgs []map[string]any) string {
	b, err := json.Marshal(convo{Provider: provider, Messages: trimHistory(provider, msgs)})
	if err != nil {
		return ""
	}
	return string(b)
}

// trimHistory bounds the stored context. It cannot simply cut the tail: a message carrying
// tool results whose request was dropped is rejected by every one of these APIs, so the cut
// moves forward to the next plain user message.
func trimHistory(provider string, msgs []map[string]any) []map[string]any {
	if len(msgs) <= maxHistory {
		return msgs
	}
	start := len(msgs) - maxHistory
	for start < len(msgs) && !safeHistoryStart(provider, msgs[start]) {
		start++
	}
	if start >= len(msgs) {
		return nil
	}
	return msgs[start:]
}

func safeHistoryStart(provider string, m map[string]any) bool {
	if provider == TransportDirect {
		u, ok := m["userInputMessage"].(map[string]any)
		if !ok {
			return false
		}
		c, _ := u["userInputMessageContext"].(map[string]any)
		return c == nil || c["toolResults"] == nil
	}
	if r, _ := m["role"].(string); r != "user" {
		return false
	}
	return !hasToolResult(m["content"])
}

// hasToolResult works on both freshly built messages and ones decoded from storage, where
// every slice and map has been flattened to []any / map[string]any.
func hasToolResult(v any) bool {
	b, err := json.Marshal(v)
	return err == nil && bytes.Contains(b, []byte(`"type":"tool_result"`))
}

// ---- dispatch ----

// ModelTurn runs one assistant turn on whichever non-CLI transport is selected. It takes and
// returns the thread's stored history as JSON so callers stay out of the wire formats.
func ModelTurn(ctx context.Context, c Config, mcpServer *server.MCPServer, histJSON, prompt string, emit func(Event)) (string, error) {
	prov := c.transport()
	if prov == TransportCLI {
		return histJSON, errors.New("ModelTurn called with the CLI transport selected")
	}
	ts, err := openToolSet(ctx, mcpServer)
	if err != nil {
		return histJSON, err
	}
	defer ts.Close()

	msgs := loadConvo(histJSON, prov)
	var next []map[string]any
	switch prov {
	case TransportDirect:
		next, err = directTurn(ctx, c, ts, msgs, prompt, emit)
	case TransportOpenAI:
		next, err = openaiTurn(ctx, c, ts, msgs, prompt, emit)
	case TransportAnthropic:
		next, err = anthropicTurn(ctx, c, ts, msgs, prompt, emit)
	}
	if len(next) == 0 {
		return histJSON, err
	}
	return saveConvo(prov, next), err
}

// ---- OpenAI (/chat/completions) ----

func openaiTurn(ctx context.Context, c Config, ts *toolSet, msgs []map[string]any, prompt string, emit func(Event)) ([]map[string]any, error) {
	p, _ := c.provider()
	if err := requireKey(p, "OpenAI"); err != nil {
		return msgs, err
	}
	tools := make([]map[string]any, 0, len(ts.tools))
	for _, t := range ts.tools {
		tools = append(tools, map[string]any{"type": "function", "function": map[string]any{
			"name": t.Name, "description": t.Description, "parameters": schemaOf(t),
		}})
	}
	msgs = append(msgs, map[string]any{"role": "user", "content": prompt})

	for round := 0; round < maxToolRounds; round++ {
		body := map[string]any{
			"model":    p.Model,
			"messages": append([]map[string]any{{"role": "system", "content": agentPrompt}}, msgs...),
			"stream":   true,
		}
		if len(tools) > 0 {
			body["tools"] = tools
			body["tool_choice"] = "auto"
		}
		text, calls, err := openaiRound(ctx, p, body, emit)
		if err != nil {
			return msgs, err
		}
		assistant := map[string]any{"role": "assistant", "content": text}
		if len(calls) > 0 {
			tc := make([]map[string]any, 0, len(calls))
			for _, call := range calls {
				tc = append(tc, map[string]any{"id": call.ID, "type": "function", "function": map[string]any{
					"name": call.Name, "arguments": nonEmptyJSON(call.Input.String()),
				}})
			}
			assistant["tool_calls"] = tc
		}
		msgs = append(msgs, assistant)
		if len(calls) == 0 {
			return msgs, nil
		}
		ts.run(ctx, calls, emit, func(tc *toolCall, out, _ string) {
			msgs = append(msgs, map[string]any{"role": "tool", "tool_call_id": tc.ID, "content": nonEmpty(out)})
		})
	}
	emit(Event{Type: "log", Text: fmt.Sprintf("stopped after %d tool rounds", maxToolRounds)})
	return msgs, nil
}

// openaiRound posts one completion and returns the assistant text plus any tool calls. It
// accepts a streamed or a whole response, because gateways that claim OpenAI compatibility
// often ignore "stream".
func openaiRound(ctx context.Context, p Provider, body map[string]any, emit func(Event)) (string, []*toolCall, error) {
	resp, err := postJSON(ctx, endpointFor(p.BaseURL, "/chat/completions"), body, func(h http.Header) {
		if p.APIKey != "" {
			h.Set("Authorization", "Bearer "+p.APIKey)
		}
	})
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()
	if err := httpError(resp, "openai"); err != nil {
		return "", nil, err
	}

	var (
		text    strings.Builder
		order   []int
		byIndex = map[int]*toolCall{}
		apiErr  error
	)
	at := func(i int) *toolCall {
		tc, ok := byIndex[i]
		if !ok {
			tc = &toolCall{}
			byIndex[i] = tc
			order = append(order, i)
		}
		return tc
	}

	if !isEventStream(resp) { // non-streaming reply: one JSON object with the whole message
		var whole struct {
			Choices []struct {
				Message struct {
					Content   string `json:"content"`
					ToolCalls []struct {
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"message"`
			} `json:"choices"`
			Error *struct{ Message string } `json:"error"`
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		if err := json.Unmarshal(raw, &whole); err != nil {
			return "", nil, fmt.Errorf("openai: unreadable response: %s", firstLine(string(raw)))
		}
		if whole.Error != nil {
			return "", nil, fmt.Errorf("openai: %s", whole.Error.Message)
		}
		if len(whole.Choices) == 0 {
			return "", nil, errors.New("openai: response had no choices")
		}
		msg := whole.Choices[0].Message
		if msg.Content != "" {
			emit(Event{Type: "text", Text: msg.Content})
			text.WriteString(msg.Content)
		}
		for i, tc := range msg.ToolCalls {
			c := at(i)
			c.ID, c.Name = tc.ID, tc.Function.Name
			c.Input.WriteString(tc.Function.Arguments)
		}
		return text.String(), ordered(order, byIndex), nil
	}

	err = sseData(resp.Body, func(payload []byte) error {
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content   string `json:"content"`
					ToolCalls []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
			Error *struct{ Message string } `json:"error"`
		}
		if json.Unmarshal(payload, &chunk) != nil {
			return nil // keep-alives and comments are not fatal
		}
		if chunk.Error != nil {
			apiErr = fmt.Errorf("openai: %s", chunk.Error.Message)
			return nil
		}
		for _, ch := range chunk.Choices {
			if ch.Delta.Content != "" {
				text.WriteString(ch.Delta.Content)
				emit(Event{Type: "text", Text: ch.Delta.Content})
			}
			for _, d := range ch.Delta.ToolCalls {
				tc := at(d.Index)
				if d.ID != "" {
					tc.ID = d.ID
				}
				if d.Function.Name != "" {
					tc.Name = d.Function.Name
				}
				tc.Input.WriteString(d.Function.Arguments)
			}
		}
		return nil
	})
	if err != nil {
		return text.String(), nil, err
	}
	if apiErr != nil {
		return text.String(), nil, apiErr
	}
	return text.String(), ordered(order, byIndex), nil
}

// ---- Anthropic (/v1/messages) ----

func anthropicTurn(ctx context.Context, c Config, ts *toolSet, msgs []map[string]any, prompt string, emit func(Event)) ([]map[string]any, error) {
	p, _ := c.provider()
	if err := requireKey(p, "Anthropic"); err != nil {
		return msgs, err
	}
	tools := make([]map[string]any, 0, len(ts.tools))
	for _, t := range ts.tools {
		tools = append(tools, map[string]any{"name": t.Name, "description": t.Description, "input_schema": schemaOf(t)})
	}
	msgs = append(msgs, map[string]any{"role": "user", "content": prompt})

	for round := 0; round < maxToolRounds; round++ {
		body := map[string]any{
			"model":      p.Model,
			"max_tokens": maxOutputTokens,
			"system":     agentPrompt,
			"messages":   msgs,
			"stream":     true,
		}
		if len(tools) > 0 {
			body["tools"] = tools
		}
		text, calls, err := anthropicRound(ctx, p, body, emit)
		if err != nil {
			return msgs, err
		}
		blocks := make([]map[string]any, 0, len(calls)+1)
		if strings.TrimSpace(text) != "" {
			blocks = append(blocks, map[string]any{"type": "text", "text": text})
		}
		for _, call := range calls {
			blocks = append(blocks, map[string]any{
				"type": "tool_use", "id": call.ID, "name": call.Name, "input": parseToolInput(call.Input.String()),
			})
		}
		if len(blocks) == 0 { // an empty assistant turn is rejected on the next request
			blocks = append(blocks, map[string]any{"type": "text", "text": " "})
		}
		msgs = append(msgs, map[string]any{"role": "assistant", "content": blocks})
		if len(calls) == 0 {
			return msgs, nil
		}
		results := make([]map[string]any, 0, len(calls))
		ts.run(ctx, calls, emit, func(tc *toolCall, out, status string) {
			results = append(results, map[string]any{
				"type": "tool_result", "tool_use_id": tc.ID, "content": nonEmpty(out), "is_error": status == "error",
			})
		})
		msgs = append(msgs, map[string]any{"role": "user", "content": results})
	}
	emit(Event{Type: "log", Text: fmt.Sprintf("stopped after %d tool rounds", maxToolRounds)})
	return msgs, nil
}

func anthropicRound(ctx context.Context, p Provider, body map[string]any, emit func(Event)) (string, []*toolCall, error) {
	resp, err := postJSON(ctx, endpointFor(p.BaseURL, "/v1/messages"), body, func(h http.Header) {
		if p.APIKey != "" {
			h.Set("x-api-key", p.APIKey)
			h.Set("Authorization", "Bearer "+p.APIKey) // gateways in front of Anthropic expect this instead
		}
		h.Set("anthropic-version", anthropicVersion)
	})
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()
	if err := httpError(resp, "anthropic"); err != nil {
		return "", nil, err
	}

	var (
		text    strings.Builder
		order   []int
		byIndex = map[int]*toolCall{}
		apiErr  error
	)

	if !isEventStream(resp) {
		var whole struct {
			Content []struct {
				Type  string         `json:"type"`
				Text  string         `json:"text"`
				ID    string         `json:"id"`
				Name  string         `json:"name"`
				Input map[string]any `json:"input"`
			} `json:"content"`
			Error *struct{ Message string } `json:"error"`
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		if err := json.Unmarshal(raw, &whole); err != nil {
			return "", nil, fmt.Errorf("anthropic: unreadable response: %s", firstLine(string(raw)))
		}
		if whole.Error != nil {
			return "", nil, fmt.Errorf("anthropic: %s", whole.Error.Message)
		}
		for i, b := range whole.Content {
			switch b.Type {
			case "text":
				if b.Text != "" {
					emit(Event{Type: "text", Text: b.Text})
					text.WriteString(b.Text)
				}
			case "tool_use":
				tc := &toolCall{ID: b.ID, Name: b.Name}
				if args, err := json.Marshal(b.Input); err == nil {
					tc.Input.Write(args)
				}
				byIndex[i] = tc
				order = append(order, i)
			}
		}
		return text.String(), ordered(order, byIndex), nil
	}

	err = sseData(resp.Body, func(payload []byte) error {
		var ev struct {
			Type         string `json:"type"`
			Index        int    `json:"index"`
			ContentBlock struct {
				Type string `json:"type"`
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"content_block"`
			Delta struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				PartialJSON string `json:"partial_json"`
			} `json:"delta"`
			Error *struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(payload, &ev) != nil {
			return nil
		}
		switch ev.Type {
		case "content_block_start":
			if ev.ContentBlock.Type == "tool_use" {
				byIndex[ev.Index] = &toolCall{ID: ev.ContentBlock.ID, Name: ev.ContentBlock.Name}
				order = append(order, ev.Index)
			}
		case "content_block_delta":
			switch ev.Delta.Type {
			case "text_delta":
				if ev.Delta.Text != "" {
					text.WriteString(ev.Delta.Text)
					emit(Event{Type: "text", Text: ev.Delta.Text})
				}
			case "input_json_delta":
				if tc := byIndex[ev.Index]; tc != nil {
					tc.Input.WriteString(ev.Delta.PartialJSON)
				}
			case "thinking_delta":
				if ev.Delta.Text != "" {
					emit(Event{Type: "thought", Text: ev.Delta.Text})
				}
			}
		case "error":
			if ev.Error != nil {
				apiErr = fmt.Errorf("anthropic: %s: %s", ev.Error.Type, ev.Error.Message)
			}
		}
		return nil
	})
	if err != nil {
		return text.String(), nil, err
	}
	if apiErr != nil {
		return text.String(), nil, apiErr
	}
	return text.String(), ordered(order, byIndex), nil
}

// ---- status ----

// ProviderStatus reports whether the selected provider transport can run. It deliberately
// makes no request: a status probe must not spend tokens or trip a rate limit.
func ProviderStatus(c Config) Status {
	p, ok := c.provider()
	if !ok {
		return Status{Problem: "no provider transport selected"}
	}
	name, path := "OpenAI", "/chat/completions"
	if c.transport() == TransportAnthropic {
		name, path = "Anthropic", "/v1/messages"
	}
	st := Status{
		Binary:    endpointFor(p.BaseURL, path),
		Found:     true,
		Version:   p.Model,
		HasAPIKey: p.APIKey != "",
		Identity:  name + " · " + p.Model,
	}
	switch {
	case p.APIKey == "" && !localEndpoint(p.BaseURL):
		st.Problem = fmt.Sprintf("No %s API key saved. Paste one in Settings > AI, or point the base URL at a local endpoint that needs no key.", name)
	default:
		st.LoggedIn = true
		st.Ready = true
	}
	return st
}

func requireKey(p Provider, name string) error {
	if p.APIKey == "" && !localEndpoint(p.BaseURL) {
		return fmt.Errorf("no %s API key saved; add one in Settings > AI", name)
	}
	if p.Model == "" {
		return fmt.Errorf("no %s model set in Settings > AI", name)
	}
	return nil
}

// ---- HTTP plumbing ----

var providerClient = &http.Client{Timeout: 10 * time.Minute}

func postJSON(ctx context.Context, endpoint string, body map[string]any, headers func(http.Header)) (*http.Response, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return nil, fmt.Errorf("bad base URL %q: %w", endpoint, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	headers(req.Header)
	return providerClient.Do(req)
}

// httpError turns a non-2xx reply into an error carrying the provider's own message, which is
// what says whether the model name, the key or the endpoint is wrong.
func httpError(resp *http.Response, who string) error {
	if resp.StatusCode/100 == 2 {
		return nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	msg := strings.TrimSpace(string(raw))
	var e struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		} `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &e) == nil {
		if e.Error.Message != "" {
			msg = e.Error.Message
		} else if e.Message != "" {
			msg = e.Message
		}
	}
	return fmt.Errorf("%s %s: %s", who, resp.Status, firstLine(msg))
}

func isEventStream(resp *http.Response) bool {
	return strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "event-stream")
}

// sseData calls fn for every `data:` payload in an SSE body, stopping at OpenAI's [DONE].
func sseData(r io.Reader, fn func([]byte) error) error {
	br := bufio.NewReaderSize(r, 1<<16)
	for {
		line, err := br.ReadString('\n')
		if s := strings.TrimRight(line, "\r\n"); s != "" {
			if payload, ok := cutPrefixFold(s, "data:"); ok {
				payload = strings.TrimSpace(payload)
				if payload == "[DONE]" {
					return nil
				}
				if payload != "" {
					if e := fn([]byte(payload)); e != nil {
						return e
					}
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func cutPrefixFold(s, prefix string) (string, bool) {
	if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
		return s[len(prefix):], true
	}
	return "", false
}

// endpointFor joins a base URL with an API path, tolerating a base that already carries all
// or part of it: "https://host", "https://host/v1" and "https://host/v1/messages" all work,
// because people paste whichever one their gateway's docs show.
func endpointFor(base, path string) string {
	b := strings.TrimRight(strings.TrimSpace(base), "/")
	p := "/" + strings.Trim(path, "/")
	if b == "" {
		return p
	}
	if strings.HasSuffix(b, p) {
		return b
	}
	segs := strings.Split(strings.Trim(p, "/"), "/")
	for i := len(segs) - 1; i > 0; i-- {
		if pre := "/" + strings.Join(segs[:i], "/"); strings.HasSuffix(b, pre) {
			return b + "/" + strings.Join(segs[i:], "/")
		}
	}
	return b + p
}

// localEndpoint reports whether a base URL points at this machine, where a key is normally
// not required (Ollama, vLLM, a local LiteLLM proxy).
func localEndpoint(base string) bool {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil {
		return false
	}
	switch host := u.Hostname(); host {
	case "localhost", "127.0.0.1", "::1", "0.0.0.0", "host.docker.internal":
		return true
	default:
		return strings.HasSuffix(host, ".localhost")
	}
}

func ordered(order []int, byIndex map[int]*toolCall) []*toolCall {
	out := make([]*toolCall, 0, len(order))
	for _, i := range order {
		if tc := byIndex[i]; tc != nil && tc.Name != "" {
			out = append(out, tc)
		}
	}
	return out
}

// nonEmptyJSON keeps tool arguments parseable: an empty stream means "no arguments".
func nonEmptyJSON(s string) string {
	if strings.TrimSpace(s) == "" {
		return "{}"
	}
	return s
}
