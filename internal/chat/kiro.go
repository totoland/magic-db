package chat

// Direct transport: talk to the Kiro/CodeWhisperer streaming backend over HTTPS instead of
// spawning `kiro-cli chat`. The CLI boots a Node agent server per turn, which measured ~32s
// to the first event; the same prompt over this transport answers in ~3s.
//
// Tools are this app's own MCP tools, executed in-process through an in-process MCP client,
// so the model is confined to them by construction: there is no agent file to go stale and
// no second process to sandbox.
//
// This calls a private API using the Kiro SSO token already on the machine and bills the
// account's Q Developer subscription. It is off by default and meant for personal use.

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

const (
	kiroRuntimeEndpoint = "https://runtime.us-east-1.kiro.dev/"
	kiroMgmtEndpoint    = "https://management.us-east-1.kiro.dev/"
	targetGenerate      = "AmazonCodeWhispererStreamingService.GenerateAssistantResponse"
	targetListProfiles  = "AmazonCodeWhispererService.ListAvailableProfiles"
	kiroUserAgent       = "KiroIDE"
	maxToolRounds       = 8
)

// ---- SSO token ----

type ssoToken struct {
	AccessToken  string   `json:"accessToken"`
	RefreshToken string   `json:"refreshToken"`
	ExpiresAt    string   `json:"expiresAt"`
	Region       string   `json:"region"`
	StartURL     string   `json:"startUrl"`
	ClientID     string   `json:"clientId"`
	ClientSecret string   `json:"clientSecret"`
	ClientIDHash string   `json:"clientIdHash"`
	Scopes       []string `json:"scopes"`

	path string
}

func (t ssoToken) expiry() time.Time {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.000000Z"} {
		if ts, err := time.Parse(layout, t.ExpiresAt); err == nil {
			return ts
		}
	}
	return time.Time{}
}

func (t ssoToken) expired() bool {
	exp := t.expiry()
	if exp.IsZero() {
		return false // unknown: let the server decide
	}
	return !exp.After(time.Now().Add(time.Minute)) // refresh a minute early
}

// ssoStartURLs lists the sso_start_url of every [sso-session] in ~/.aws/config. The token
// Kiro actually refreshes carries no scopes, so it is matched by start URL instead.
func ssoStartURLs() map[string]bool {
	out := map[string]bool{}
	home, _ := os.UserHomeDir()
	data, err := os.ReadFile(filepath.Join(home, ".aws", "config"))
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "sso_start_url") {
			continue
		}
		if i := strings.Index(line, "="); i > 0 {
			u := strings.TrimRight(strings.TrimSpace(line[i+1:]), "/")
			if i := strings.Index(u, "#"); i >= 0 {
				u = strings.TrimRight(u[:i], "/")
			}
			if u != "" {
				out[u] = true
			}
		}
	}
	return out
}

func ssoCacheDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".aws", "sso", "cache")
}

// freshestToken returns the newest cached token usable for the Kiro backend: one carrying a
// codewhisperer scope, or one whose startUrl matches a configured SSO session.
func freshestToken() (ssoToken, error) {
	paths, _ := filepath.Glob(filepath.Join(ssoCacheDir(), "*.json"))
	starts := ssoStartURLs()
	var found []ssoToken
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var t ssoToken
		if json.Unmarshal(data, &t) != nil || t.AccessToken == "" {
			continue
		}
		match := false
		for _, sc := range t.Scopes {
			if strings.Contains(sc, "codewhisperer") {
				match = true
			}
		}
		if u := strings.TrimRight(strings.SplitN(t.StartURL, "#", 2)[0], "/"); !match && u != "" && starts[u] {
			match = true
		}
		if !match {
			continue
		}
		t.path = p
		found = append(found, t)
	}
	if len(found) == 0 {
		return ssoToken{}, fmt.Errorf("no Kiro/AWS SSO token found in %s — sign in with Kiro, or run `aws sso login`", ssoCacheDir())
	}
	sort.Slice(found, func(i, j int) bool { return found[i].expiry().After(found[j].expiry()) })
	// Prefer the newest token that can still be renewed.
	for _, t := range found {
		if !t.expired() || t.RefreshToken != "" {
			return t, nil
		}
	}
	return found[0], nil
}

// refresh exchanges the refresh token for a new access token and rewrites the cache file.
func (t *ssoToken) refresh(ctx context.Context) error {
	if t.RefreshToken == "" {
		return fmt.Errorf("token expired and no refresh token is stored")
	}
	id, secret := t.ClientID, t.ClientSecret
	if id == "" || secret == "" {
		reg, err := os.ReadFile(filepath.Join(ssoCacheDir(), t.ClientIDHash+".json"))
		if err != nil {
			return fmt.Errorf("token expired and its client registration is missing: %w", err)
		}
		var r struct{ ClientID, ClientSecret string }
		if err := json.Unmarshal(reg, &r); err != nil {
			return err
		}
		id, secret = r.ClientID, r.ClientSecret
	}
	region := strings.TrimSpace(t.Region)
	if region == "" {
		region = ssoRegion()
	}
	body, _ := json.Marshal(map[string]string{
		"clientId": id, "clientSecret": secret,
		"grantType": "refresh_token", "refreshToken": t.RefreshToken,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://oidc."+region+".amazonaws.com/token", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != 200 {
		if strings.Contains(string(raw), "invalid_grant") {
			return fmt.Errorf("your SSO session has expired. Sign in again (Kiro, or `aws sso login%s`) and retry", ssoSessionFlag())
		}
		return fmt.Errorf("sso refresh failed (%d): %s", resp.StatusCode, firstLine(string(raw)))
	}
	var out struct {
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
		ExpiresIn    int    `json:"expiresIn"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return err
	}
	t.AccessToken = out.AccessToken
	if out.RefreshToken != "" {
		t.RefreshToken = out.RefreshToken
	}
	t.ExpiresAt = time.Now().UTC().Add(time.Duration(out.ExpiresIn) * time.Second).Format("2006-01-02T15:04:05.000000Z")
	if t.path != "" { // keep the cache in step so Kiro itself sees the new token
		if cur, err := os.ReadFile(t.path); err == nil {
			var m map[string]any
			if json.Unmarshal(cur, &m) == nil {
				m["accessToken"], m["refreshToken"], m["expiresAt"] = t.AccessToken, t.RefreshToken, t.ExpiresAt
				if upd, err := json.MarshalIndent(m, "", "  "); err == nil {
					_ = os.WriteFile(t.path, upd, 0o600)
				}
			}
		}
	}
	return nil
}

// ssoRegion reads sso_region from ~/.aws/config, defaulting to us-east-1. SSO OIDC token
// refresh is regional; using the wrong region returns a bare 400 invalid_request.
func ssoRegion() string {
	home, _ := os.UserHomeDir()
	data, err := os.ReadFile(filepath.Join(home, ".aws", "config"))
	if err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "sso_region") {
				if i := strings.Index(line, "="); i > 0 {
					if r := strings.TrimSpace(line[i+1:]); r != "" {
						return r
					}
				}
			}
		}
	}
	return "us-east-1"
}

// ssoSessionFlag returns " --sso-session <name>" when exactly one session is configured,
// so the error message can name the command to run.
func ssoSessionFlag() string {
	home, _ := os.UserHomeDir()
	data, err := os.ReadFile(filepath.Join(home, ".aws", "config"))
	if err != nil {
		return ""
	}
	var names []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[sso-session ") && strings.HasSuffix(line, "]") {
			names = append(names, strings.TrimSuffix(strings.TrimPrefix(line, "[sso-session "), "]"))
		}
	}
	if len(names) == 1 {
		return " --sso-session " + names[0]
	}
	return ""
}

// kiroAuth caches the bearer token and profile ARN between turns.
type kiroAuth struct {
	mu      sync.Mutex
	token   ssoToken
	profile string
}

var auth kiroAuth

func (a *kiroAuth) bearer(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if v := strings.TrimSpace(os.Getenv("Q_BEARER_TOKEN")); v != "" {
		return v, nil
	}
	if a.token.AccessToken == "" || a.token.expired() {
		t, err := freshestToken()
		if err != nil {
			return "", err
		}
		if t.expired() {
			if err := t.refresh(ctx); err != nil {
				return "", err
			}
		}
		a.token = t
	}
	return a.token.AccessToken, nil
}

func (a *kiroAuth) profileARN(ctx context.Context) (string, error) {
	if v := strings.TrimSpace(os.Getenv("Q_PROFILE_ARN")); v != "" {
		return v, nil
	}
	a.mu.Lock()
	cached := a.profile
	a.mu.Unlock()
	if cached != "" {
		return cached, nil
	}
	tok, err := a.bearer(ctx)
	if err != nil {
		return "", err
	}
	body, _ := json.Marshal(map[string]any{"maxResults": 10})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, kiroMgmtEndpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/x-amz-json-1.0")
	req.Header.Set("X-Amz-Target", targetListProfiles)
	req.Header.Set("x-amzn-codewhisperer-optout", "true")
	req.Header.Set("User-Agent", kiroUserAgent)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("could not list Q Developer profiles (%d): %s", resp.StatusCode, firstLine(string(raw)))
	}
	var out struct {
		Profiles []struct{ Arn string } `json:"profiles"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Profiles) == 0 {
		return "", fmt.Errorf("no Q Developer profile for this account; set Q_PROFILE_ARN")
	}
	a.mu.Lock()
	a.profile = out.Profiles[0].Arn
	a.mu.Unlock()
	return a.profile, nil
}

// ---- AWS event-stream framing ----
//
// message = prelude(totalLen u32, headersLen u32, crc u32) | headers | payload | crc u32

type esMessage struct {
	Headers map[string]string
	Payload []byte
}

func decodeEventStream(r io.Reader, fn func(esMessage) error) error {
	br := make([]byte, 0, 64*1024)
	buf := make([]byte, 32*1024)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			br = append(br, buf[:n]...)
			for {
				if len(br) < 12 {
					break
				}
				total := binary.BigEndian.Uint32(br[0:4])
				if total < 16 || total > 64<<20 {
					return fmt.Errorf("event stream: bad frame length %d", total)
				}
				if uint32(len(br)) < total {
					break
				}
				hdrLen := binary.BigEndian.Uint32(br[4:8])
				frame := br[:total]
				br = br[total:]
				headers := frame[12 : 12+hdrLen]
				payload := frame[12+hdrLen : total-4]
				msg := esMessage{Headers: parseHeaders(headers), Payload: payload}
				if err := fn(msg); err != nil {
					return err
				}
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func parseHeaders(b []byte) map[string]string {
	out := map[string]string{}
	for len(b) > 0 {
		nameLen := int(b[0])
		if len(b) < 1+nameLen+1 {
			return out
		}
		name := string(b[1 : 1+nameLen])
		typ := b[1+nameLen]
		rest := b[2+nameLen:]
		var val string
		switch typ {
		case 0, 1: // bool
			val = map[bool]string{true: "true", false: "false"}[typ == 0]
		case 2: // byte
			if len(rest) < 1 {
				return out
			}
			rest = rest[1:]
		case 3: // int16
			if len(rest) < 2 {
				return out
			}
			rest = rest[2:]
		case 4: // int32
			if len(rest) < 4 {
				return out
			}
			rest = rest[4:]
		case 5, 8: // int64, timestamp
			if len(rest) < 8 {
				return out
			}
			rest = rest[8:]
		case 6, 7: // bytes, string
			if len(rest) < 2 {
				return out
			}
			l := int(binary.BigEndian.Uint16(rest[0:2]))
			if len(rest) < 2+l {
				return out
			}
			val = string(rest[2 : 2+l])
			rest = rest[2+l:]
		case 9: // uuid
			if len(rest) < 16 {
				return out
			}
			rest = rest[16:]
		default:
			return out
		}
		out[name] = val
		b = rest
	}
	return out
}

// ---- conversation ----

type qToolSpec struct {
	ToolSpecification struct {
		Name        string         `json:"name"`
		Description string         `json:"description"`
		InputSchema map[string]any `json:"inputSchema"`
	} `json:"toolSpecification"`
}

type qToolUse struct {
	ToolUseID string         `json:"toolUseId"`
	Name      string         `json:"name"`
	Input     map[string]any `json:"input"`
}

type qToolResult struct {
	ToolUseID string              `json:"toolUseId"`
	Content   []map[string]string `json:"content"`
	Status    string              `json:"status"`
}

// toolCall accumulates a streamed toolUseEvent.
type toolCall struct {
	ID    string
	Name  string
	Input strings.Builder
	Done  bool
}

// DirectTurn runs one assistant turn against the Kiro backend, executing this app's MCP
// tools in-process until the model stops asking for them.
func DirectTurn(ctx context.Context, c Config, mcpServer *server.MCPServer, history []map[string]any, prompt string, emit func(Event)) ([]map[string]any, error) {
	cli, err := client.NewInProcessClient(mcpServer)
	if err != nil {
		return history, fmt.Errorf("in-process MCP client: %w", err)
	}
	defer cli.Close()
	if err := cli.Start(ctx); err != nil {
		return history, err
	}
	var initReq mcp.InitializeRequest
	initReq.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	initReq.Params.ClientInfo = mcp.Implementation{Name: "sqlmcp-chat", Version: "1.0.0"}
	if _, err := cli.Initialize(ctx, initReq); err != nil {
		return history, err
	}
	listed, err := cli.ListTools(ctx, mcp.ListToolsRequest{})
	if err != nil {
		return history, err
	}
	specs := make([]qToolSpec, 0, len(listed.Tools))
	for _, t := range listed.Tools {
		var s qToolSpec
		s.ToolSpecification.Name = t.Name
		s.ToolSpecification.Description = t.Description
		schema, _ := json.Marshal(t.InputSchema)
		var m map[string]any
		_ = json.Unmarshal(schema, &m)
		if m == nil {
			m = map[string]any{"type": "object"}
		}
		s.ToolSpecification.InputSchema = map[string]any{"json": m}
		specs = append(specs, s)
	}

	arn, err := auth.profileARN(ctx)
	if err != nil {
		return history, err
	}

	content := strings.TrimSpace(agentPrompt + "\n\n" + prompt)
	var pendingResults []qToolResult

	for round := 0; round < maxToolRounds; round++ {
		userMsg := map[string]any{"content": content, "origin": "KIRO_CLI"}
		mctx := map[string]any{"tools": specs}
		if len(pendingResults) > 0 {
			mctx["toolResults"] = pendingResults
		}
		userMsg["userInputMessageContext"] = mctx
		if m := c.modelFlag(); m != "" {
			userMsg["modelId"] = m
		}
		payload := map[string]any{
			"conversationState": map[string]any{
				"chatTriggerType": "MANUAL",
				"currentMessage":  map[string]any{"userInputMessage": userMsg},
				"history":         history,
			},
			"profileArn": arn,
		}

		text, calls, err := streamOnce(ctx, payload, emit)
		if err != nil {
			return history, err
		}

		// Record this exchange so later rounds and turns keep their context.
		histUser := map[string]any{"content": content, "origin": "KIRO_CLI"}
		if len(pendingResults) > 0 {
			histUser["userInputMessageContext"] = map[string]any{"toolResults": pendingResults}
		}
		history = append(history, map[string]any{"userInputMessage": histUser})
		assistant := map[string]any{"content": text}
		if len(calls) > 0 {
			uses := make([]qToolUse, 0, len(calls))
			for _, tc := range calls {
				uses = append(uses, qToolUse{ToolUseID: tc.ID, Name: tc.Name, Input: parseToolInput(tc.Input.String())})
			}
			assistant["toolUses"] = uses
		}
		history = append(history, map[string]any{"assistantResponseMessage": assistant})

		if len(calls) == 0 {
			return history, nil
		}

		pendingResults = pendingResults[:0]
		for _, tc := range calls {
			args := parseToolInput(tc.Input.String())
			emit(Event{Type: "tool_call", ToolID: tc.ID, Title: tc.Name, Status: "in_progress", Input: args})
			out, status := callMCPTool(ctx, cli, tc.Name, args)
			emit(Event{Type: "tool_result", ToolID: tc.ID, Title: tc.Name, Status: status, Output: out})
			pendingResults = append(pendingResults, qToolResult{
				ToolUseID: tc.ID,
				Content:   []map[string]string{{"text": nonEmpty(out)}},
				Status:    status,
			})
		}
		content = " " // the next turn carries only tool results; Q rejects empty content
	}
	emit(Event{Type: "log", Text: fmt.Sprintf("stopped after %d tool rounds", maxToolRounds)})
	return history, nil
}

func nonEmpty(s string) string {
	if strings.TrimSpace(s) == "" {
		return " "
	}
	return s
}

func parseToolInput(s string) map[string]any {
	s = strings.TrimSpace(s)
	if s == "" {
		return map[string]any{}
	}
	var m map[string]any
	if json.Unmarshal([]byte(s), &m) != nil {
		return map[string]any{}
	}
	return m
}

func callMCPTool(ctx context.Context, cli *client.Client, name string, args map[string]any) (string, string) {
	var req mcp.CallToolRequest
	req.Params.Name = name
	req.Params.Arguments = args
	res, err := cli.CallTool(ctx, req)
	if err != nil {
		return err.Error(), "error"
	}
	var sb strings.Builder
	for _, c := range res.Content {
		if tc, ok := mcp.AsTextContent(c); ok {
			sb.WriteString(tc.Text)
		}
	}
	if res.IsError {
		return sb.String(), "error"
	}
	return sb.String(), "success"
}

// streamOnce posts one request and streams its events, returning the assistant text and any
// tool calls the model asked for.
func streamOnce(ctx context.Context, payload map[string]any, emit func(Event)) (string, []*toolCall, error) {
	tok, err := auth.bearer(ctx)
	if err != nil {
		return "", nil, err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, kiroRuntimeEndpoint, bytes.NewReader(body))
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/x-amz-json-1.0")
	req.Header.Set("X-Amz-Target", targetGenerate)
	req.Header.Set("x-amzn-codewhisperer-optout", "true")
	req.Header.Set("User-Agent", kiroUserAgent)

	resp, err := (&http.Client{Timeout: 10 * time.Minute}).Do(req)
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(strings.ReplaceAll(resp.Header.Get("Content-Type"), "-", ""), "eventstream") {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return "", nil, fmt.Errorf("kiro backend %d: %s", resp.StatusCode, firstLine(strings.TrimSpace(string(raw))))
	}

	var (
		text    strings.Builder
		order   []string
		byID    = map[string]*toolCall{}
		lastErr error
	)
	err = decodeEventStream(resp.Body, func(m esMessage) error {
		switch m.Headers[":event-type"] {
		case "assistantResponseEvent":
			var p struct {
				Content string `json:"content"`
			}
			if json.Unmarshal(m.Payload, &p) == nil && p.Content != "" {
				text.WriteString(p.Content)
				emit(Event{Type: "text", Text: p.Content})
			}
		case "toolUseEvent":
			var p struct {
				ToolUseID string `json:"toolUseId"`
				Name      string `json:"name"`
				Input     string `json:"input"`
				Stop      bool   `json:"stop"`
			}
			if json.Unmarshal(m.Payload, &p) != nil || p.ToolUseID == "" {
				return nil
			}
			tc, ok := byID[p.ToolUseID]
			if !ok {
				tc = &toolCall{ID: p.ToolUseID, Name: p.Name}
				byID[p.ToolUseID] = tc
				order = append(order, p.ToolUseID)
			}
			if p.Name != "" {
				tc.Name = p.Name
			}
			tc.Input.WriteString(p.Input)
			if p.Stop {
				tc.Done = true
			}
		default:
			if t := m.Headers[":exception-type"]; t != "" {
				lastErr = fmt.Errorf("%s: %s", t, firstLine(string(m.Payload)))
			}
		}
		return nil
	})
	if err != nil {
		return text.String(), nil, err
	}
	if lastErr != nil {
		return text.String(), nil, lastErr
	}
	calls := make([]*toolCall, 0, len(order))
	for _, id := range order {
		calls = append(calls, byID[id])
	}
	return text.String(), calls, nil
}

// DirectStatus reports whether the direct transport can run.
func DirectStatus(ctx context.Context) (ok bool, detail string) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if _, err := auth.bearer(ctx); err != nil {
		return false, err.Error()
	}
	arn, err := auth.profileARN(ctx)
	if err != nil {
		return false, err.Error()
	}
	short := arn
	if i := strings.LastIndex(arn, "/"); i >= 0 {
		short = arn[i+1:]
	}
	return true, "Kiro SSO token found; Q Developer profile " + short
}
