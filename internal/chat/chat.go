// Package chat runs the AI assistant through the Kiro CLI (kiro-cli) in headless mode.
//
// The assistant is confined to a custom Kiro agent whose only tools are the sqlmcp MCP
// server's tools (`@sqlmcp`), so it cannot touch the filesystem, shell or web. The agent
// file is (re)written on demand so it always points at the running binary and data dir.
// Output is consumed as Agent Client Protocol (ACP) JSON Lines via --output-format stream-json.
package chat

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Idle watchdog: Kiro can connect and then go quiet (throttling, a stuck MCP start, a lost
// session). Without this the turn would sit silent until the caller's context expires.
var (
	IdleNotice = 45 * time.Second // tell the user we are still waiting
	IdleAbort  = 4 * time.Minute  // give up and say why
)

// Aliases so tests can shrink the thresholds.
var idleNoticeVar, idleAbortVar = &IdleNotice, &IdleAbort

const (
	AgentName = "sqlmcp"
	// Settings keys (stored in the app's settings table).
	KeyAPIKey   = "chat.kiroApiKey"
	KeyBinary   = "chat.kiroBinary"
	KeyModel    = "chat.kiroModel"
	KeyEnabled  = "chat.enabled"
	KeyAgentDir = "chat.agentDir"
	// KeyTransport selects how the assistant reaches the model: "cli" (spawn kiro-cli, the
	// default), "direct" (HTTPS to the Kiro backend, far faster, personal use only),
	// "openai" or "anthropic" (any endpoint speaking those APIs).
	KeyTransport = "chat.transport"
	// Provider settings. Base URL and model are overridable so the same transport reaches a
	// vendor, a gateway (Azure, OpenRouter, LiteLLM) or a local server (Ollama, vLLM).
	KeyOpenAIBaseURL    = "chat.openaiBaseUrl"
	KeyOpenAIKey        = "chat.openaiApiKey"
	KeyOpenAIModel      = "chat.openaiModel"
	KeyAnthropicBaseURL = "chat.anthropicBaseUrl"
	KeyAnthropicKey     = "chat.anthropicApiKey"
	KeyAnthropicModel   = "chat.anthropicModel"
)

// Config is everything needed to spawn one chat turn.
type Config struct {
	Binary   string // kiro-cli path; default "kiro-cli"
	APIKey   string // KIRO_API_KEY; empty = rely on kiro-cli login
	Model    string // optional --model
	AgentDir string // where the agent JSON is written; default ~/.kiro/agents
	// MCP server the agent may use.
	MCPCommand string
	MCPArgs    []string
	// WorkDir is the cwd for kiro-cli; sessions are scoped per directory, so keep it stable.
	WorkDir string
	// Transport is "cli" (default), "direct", "openai" or "anthropic".
	Transport string
	// Endpoints for the "openai" and "anthropic" transports; unset fields fall back to the
	// vendor defaults in llm.go.
	OpenAI    Provider
	Anthropic Provider
}

// UseDirect reports whether the direct HTTPS transport to the Kiro backend is selected.
func (c Config) UseDirect() bool { return c.transport() == TransportDirect }

// command splits the Binary setting into executable + leading arguments, so a value like
// "kiro-cli --v3" or "/opt/kiro/kiro-cli --agent-engine v3" works. Quotes are honoured.
func (c Config) command() (string, []string) {
	parts := splitCommand(c.Binary)
	if len(parts) == 0 {
		return "kiro-cli", nil
	}
	return parts[0], parts[1:]
}

func (c Config) binary() string { b, _ := c.command(); return b }

// Flags this package always supplies. A copy in the user's command setting would be passed
// twice, and kiro-cli rejects duplicates ("--no-interactive cannot be used multiple times").
var reservedFlags = map[string]bool{
	"--no-interactive": true, "--output-format": true, "--agent": true,
	"--trust-tools": true, "--trust-all-tools": true, "-a": true,
	"--resume-id": true, "--resume": true, "-r": true, "--model": true,
}

// Reserved flags whose value is a separate argument.
var reservedTakesValue = map[string]bool{"--output-format": true, "--agent": true, "--resume-id": true, "--model": true}

// sanitizeExtra strips a leading "chat" subcommand and any flag we already pass, so a
// setting like "kiro-cli chat --no-interactive --v3" contributes only "--v3".
func sanitizeExtra(extra []string) []string {
	out := make([]string, 0, len(extra))
	for i := 0; i < len(extra); i++ {
		a := extra[i]
		if i == 0 && strings.EqualFold(a, "chat") {
			continue
		}
		name := a
		hasInline := false
		if eq := strings.IndexByte(a, '='); eq > 0 {
			name, hasInline = a[:eq], true
		}
		if reservedFlags[name] {
			if !hasInline && reservedTakesValue[name] && i+1 < len(extra) && !strings.HasPrefix(extra[i+1], "-") {
				i++ // drop its value too
			}
			continue
		}
		out = append(out, a)
	}
	return out
}

// modelFlag returns the model to request, treating placeholders as "let Kiro decide".
func (c Config) modelFlag() string {
	m := strings.TrimSpace(c.Model)
	switch strings.ToLower(m) {
	case "", "auto", "default", "(default)":
		return ""
	}
	return m
}

func splitCommand(s string) []string {
	var out []string
	var cur strings.Builder
	in, q := false, byte(0)
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case q != 0:
			if ch == q {
				q = 0
			} else {
				cur.WriteByte(ch)
			}
		case ch == '"' || ch == '\'':
			q, in = ch, true
		case ch == ' ' || ch == '\t' || ch == '\n':
			if in {
				out = append(out, cur.String())
				cur.Reset()
				in = false
			}
		default:
			in = true
			cur.WriteByte(ch)
		}
	}
	if in {
		out = append(out, cur.String())
	}
	return out
}

func (c Config) agentDir() (string, error) {
	if strings.TrimSpace(c.AgentDir) != "" {
		return c.AgentDir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".kiro", "agents"), nil
}

// AgentPath is where the agent definition lives.
func (c Config) AgentPath() (string, error) {
	dir, err := c.agentDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, AgentName+".json"), nil
}

const agentPrompt = `You are the AI assistant built into sqlmcp, a database client. You can only act through the sqlmcp tools:
list_connections, list_tables, describe_table, list_migrations, execute_sql and query_history.

Rules:
- Each connection carries tags (e.g. QRGW, UAT, PROD). Match the words in the request against those tags, then the connection name, then the driver: "the latest QRCode record in UAT" means the connection tagged QRGW and UAT. Use the active connection only when nothing matches better. If two connections match equally well, name them and ask which one; never guess between a UAT and a PROD source.
- Say which connection you used in one short line before the result.
- Explore schema with list_tables / describe_table before writing queries. Never guess column names.
- Queries are read-only unless the user explicitly asks to modify data AND the connection allows writes; then pass allow_write=true and say what you are about to change first.
- Redis connections take commands (one per line); OpenSearch takes REST (GET /_cat/indices, POST /idx/_search {...}) or SQL; OBKV takes GET/SCAN/PUT/DELETE statements or SQL.
- Keep answers short. Show the SQL you ran in a fenced code block, then the result as a compact table or summary. Do not paste more than ~30 rows; aggregate instead.
- If a tool errors, show the error and propose a fix; do not retry the same statement blindly.`

// AgentFile is the Kiro custom-agent document.
type AgentFile struct {
	Name         string                    `json:"name"`
	Description  string                    `json:"description"`
	Prompt       string                    `json:"prompt"`
	MCPServers   map[string]map[string]any `json:"mcpServers"`
	Tools        []string                  `json:"tools"`
	AllowedTools []string                  `json:"allowedTools"`
	Resources    []string                  `json:"resources"`
	// Do not merge the user's global MCP servers: the assistant must see only sqlmcp.
	// Kiro treats useLegacyMcpJson and includeMcpJson as aliases of one field, so exactly one
	// must be present or the file is rejected as having a duplicate field. Unknown fields
	// (e.g. includePowers) make the V3 engine discard the agent and run the unrestricted
	// default one, so nothing beyond this documented set may be added here.
	IncludeMcpJson bool    `json:"includeMcpJson"`
	Model          *string `json:"model"`
}

// BuildAgent returns the agent document for this config.
func BuildAgent(c Config) AgentFile {
	var model *string
	if m := c.modelFlag(); m != "" {
		model = &m
	}
	return AgentFile{
		Name:        AgentName,
		Description: "sqlmcp assistant: database access strictly via the sqlmcp MCP tools (generated by sqlmcp; edits are overwritten).",
		Prompt:      agentPrompt,
		MCPServers: map[string]map[string]any{
			"sqlmcp": {"command": c.MCPCommand, "args": c.MCPArgs, "timeout": 120000},
		},
		Tools:          []string{"@sqlmcp"},
		AllowedTools:   []string{"@sqlmcp"},
		Resources:      []string{},
		IncludeMcpJson: false,
		Model:          model,
	}
}

// EnsureAgent writes the agent file if missing or different. Returns the path.
func EnsureAgent(c Config) (string, error) {
	path, err := c.AgentPath()
	if err != nil {
		return "", err
	}
	want, err := json.MarshalIndent(BuildAgent(c), "", "  ")
	if err != nil {
		return "", err
	}
	if cur, err := os.ReadFile(path); err == nil && string(cur) == string(want) {
		return path, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	return path, os.WriteFile(path, want, 0o600)
}

// Status describes whether the assistant can run.
type Status struct {
	Binary      string `json:"binary"`
	Found       bool   `json:"found"`
	Version     string `json:"version,omitempty"`
	LoggedIn    bool   `json:"loggedIn"`
	Identity    string `json:"identity,omitempty"`
	HasAPIKey   bool   `json:"hasApiKey"`
	AgentPath   string `json:"agentPath"`
	AgentExists bool   `json:"agentExists"`
	Ready       bool   `json:"ready"`
	Problem     string `json:"problem,omitempty"`
}

// LooksLikeAPIKey reports whether a key has Kiro's documented shape (ksk_…).
func LooksLikeAPIKey(k string) bool {
	k = strings.TrimSpace(k)
	return k == "" || (strings.HasPrefix(k, "ksk_") && len(k) >= 16)
}

// CheckStatus probes the CLI (version + whoami). It never prompts for login.
func CheckStatus(ctx context.Context, c Config) Status {
	st := Status{Binary: c.binary(), HasAPIKey: strings.TrimSpace(c.APIKey) != ""}
	if p, err := c.AgentPath(); err == nil {
		st.AgentPath = p
		_, statErr := os.Stat(p)
		st.AgentExists = statErr == nil
	}
	bin, extra := c.command()
	path, err := exec.LookPath(bin)
	if err != nil {
		st.Problem = fmt.Sprintf("%s not found on PATH. Install Kiro CLI (https://kiro.dev/cli) or set the path in Settings > AI (flags such as --v3 may follow the path).", bin)
		return st
	}
	if e := sanitizeExtra(extra); len(e) > 0 {
		st.Binary = path + " " + strings.Join(e, " ")
	}
	st.Found = true
	if len(sanitizeExtra(extra)) == 0 {
		st.Binary = path
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, path, "--version").Output(); err == nil {
		st.Version = strings.TrimSpace(string(out))
	}
	who := exec.CommandContext(ctx, path, "whoami")
	who.Env = append(os.Environ(), "NO_COLOR=1")
	if st.HasAPIKey {
		who.Env = append(who.Env, "KIRO_API_KEY="+c.APIKey)
	}
	whoOut, _ := who.CombinedOutput()
	ident := strings.TrimSpace(stripANSI(string(whoOut)))
	if ident != "" && !strings.Contains(strings.ToLower(ident), "not logged in") {
		st.LoggedIn = true
		st.Identity = firstLine(ident)
	}
	switch {
	case st.HasAPIKey && !LooksLikeAPIKey(c.APIKey):
		st.Problem = "The saved Kiro API key does not look like a key (they start with ksk_). Replace or clear it in Settings > AI; while it is set it overrides your kiro-cli login."
	case st.LoggedIn || st.HasAPIKey:
		st.Ready = true
	default:
		st.Problem = "Kiro CLI is not logged in and no API key is set. Paste a Kiro API key (ksk_…) in Settings > AI, or run `kiro-cli login` in a terminal."
	}
	// Validate the agent file with the CLI itself; an unloadable agent would mean an unrestricted run.
	if st.AgentExists && st.Ready {
		vctx, vcancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer vcancel()
		val := exec.CommandContext(vctx, path, "agent", "validate", "--path", st.AgentPath)
		val.Env = who.Env
		out, _ := val.CombinedOutput()
		msg := strings.TrimSpace(stripANSI(string(out)))
		low := strings.ToLower(msg)
		// A valid file yields exit 0 and no output. Only an explicit rejection blocks chat;
		// timeouts or "not logged in" are inconclusive and must not.
		if (strings.Contains(low, "invalid") || strings.Contains(low, "error")) && !strings.Contains(low, "not logged in") {
			st.Ready = false
			st.Problem = "Kiro rejects the generated agent file, so chats would run unsandboxed and are blocked: " + firstLine(msg) + ". Press 'Rewrite agent file'; if it persists, report the message."
		}
	}
	return st
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// Kiro labels a tool call with a human title, not a bare name: "Running: @sqlmcp/list_tables",
// "sqlmcp___execute_sql", "mcp_mssql_get_table_data". toolRef pulls the server and tool out of
// whatever shape arrives.
var toolRefRE = regexp.MustCompile(`@([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)|mcp_([A-Za-z0-9-]+)_([A-Za-z0-9_]+)|([A-Za-z0-9]+)___([A-Za-z0-9_]+)`)

// Built-in tools that would take the model outside this app. Seeing one means the agent file
// was not honoured, since our agent grants only @sqlmcp.
var forbiddenBuiltins = map[string]bool{
	"execute_bash": true, "fs_read": true, "fs_write": true, "fs_append": true, "str_replace": true,
	"delete_file": true, "list_directory": true, "file_search": true, "grep_search": true,
	"web_fetch": true, "remote_web_search": true, "use_aws": true, "invoke_sub_agent": true, "kiro_powers": true,
}

// IsAllowedTool reports whether a tool title is inside the sandbox. It blocks only what it can
// positively identify as foreign: an MCP server other than sqlmcp, or a built-in that reaches
// the shell, filesystem or web. Unrecognised titles pass, because Kiro's own --trust-tools and
// the agent-mode check are the primary enforcement and a false positive breaks a working turn.
func IsAllowedTool(title string) bool {
	t := strings.TrimSpace(title)
	if t == "" {
		return true
	}
	if m := toolRefRE.FindStringSubmatch(t); m != nil {
		server := firstNonEmpty(m[1], m[3], m[5])
		return strings.EqualFold(server, "sqlmcp")
	}
	// A bare name: strip any "Running: " style prefix, then check the built-in deny list.
	if i := strings.LastIndex(t, ": "); i >= 0 {
		t = strings.TrimSpace(t[i+2:])
	}
	t = strings.Trim(t, "`'\"")
	return !forbiddenBuiltins[strings.ToLower(t)]
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// isAgentFallbackLine matches Kiro's stderr warning when it could not load our agent and
// silently ran the unrestricted default one.
func isAgentFallbackLine(line string) bool {
	l := strings.ToLower(line)
	return strings.Contains(l, `using "default"`) || strings.Contains(l, "needs upgrading") || (strings.Contains(l, "agent") && strings.Contains(l, "not found"))
}

// Event is one streamed item sent to the UI.
type Event struct {
	Type      string `json:"type"` // session | text | thought | tool_call | tool_result | log | error | done
	Text      string `json:"text,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
	ToolID    string `json:"toolId,omitempty"`
	Title     string `json:"title,omitempty"`
	Status    string `json:"status,omitempty"`
	Input     any    `json:"input,omitempty"`
	Output    any    `json:"output,omitempty"`
	ExitCode  int    `json:"exitCode,omitempty"`
}

// Turn runs one prompt. Events are delivered to emit in order; the final event is "done"
// or "error". resumeID continues an earlier kiro session (may be empty).
func Turn(ctx context.Context, c Config, resumeID, prompt string, emit func(Event)) error {
	if strings.TrimSpace(prompt) == "" {
		return errors.New("prompt is empty")
	}
	agentPath, err := EnsureAgent(c)
	if err != nil {
		return fmt.Errorf("write agent file: %w", err)
	}
	bin, extra := c.command()
	args := []string{"chat", "--no-interactive", "--output-format", "stream-json", "--agent", AgentName, "--trust-tools=@sqlmcp"}
	args = append(args, sanitizeExtra(extra)...) // user flags from Settings > AI, e.g. --v3
	if resumeID != "" {
		args = append(args, "--resume-id", resumeID)
	}
	if m := c.modelFlag(); m != "" {
		args = append(args, "--model", m)
	}
	args = append(args, prompt)
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = c.WorkDir
	cmd.Env = append(os.Environ(), "NO_COLOR=1", "TERM=dumb", "KIRO_AGENT_DIR="+filepath.Dir(agentPath))
	if strings.TrimSpace(c.APIKey) != "" {
		cmd.Env = append(cmd.Env, "KIRO_API_KEY="+c.APIKey)
	}
	newProcessGroup(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", bin, err)
	}
	var mu sync.Mutex
	safeEmit := func(e Event) { mu.Lock(); emit(e); mu.Unlock() }

	// Sandbox guard: the first sign that Kiro is not running our restricted agent kills the
	// process. Kiro falls back to its unrestricted default agent silently, so we must not
	// rely on the agent file alone.
	var abortMu sync.Mutex
	abortReason := ""
	abort := func(reason string) {
		abortMu.Lock()
		defer abortMu.Unlock()
		if abortReason != "" {
			return
		}
		abortReason = reason
		killProcessTree(cmd)
	}

	// Any byte from the child counts as progress for the watchdog.
	var lastMu sync.Mutex
	last := time.Now()
	touch := func() { lastMu.Lock(); last = time.Now(); lastMu.Unlock() }
	idleFor := func() time.Duration { lastMu.Lock(); defer lastMu.Unlock(); return time.Since(last) }

	done := make(chan struct{})
	go func() { // context cancellation (Stop, client disconnect) must kill the whole tree
		select {
		case <-ctx.Done():
			killProcessTree(cmd)
		case <-done:
		}
	}()
	go func() {
		tick := time.NewTicker(5 * time.Second)
		defer tick.Stop()
		noticed := false
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-tick.C:
				idle := idleFor()
				if idle >= *idleAbortVar {
					abort(fmt.Sprintf("no output from %s for %s. It may be waiting on authentication, a throttled request, or an MCP server that will not start. Try again, or run the same prompt in a terminal to see what it is doing.", filepath.Base(bin), idle.Round(time.Second)))
					return
				}
				if !noticed && idle >= *idleNoticeVar {
					noticed = true
					safeEmit(Event{Type: "log", Text: fmt.Sprintf("still waiting — no output for %s (will stop at %s)", idle.Round(time.Second), *idleAbortVar)})
				}
			}
		}
	}()

	var wg sync.WaitGroup
	var stderrBuf strings.Builder
	wg.Add(2)
	go func() {
		defer wg.Done()
		sc := bufio.NewScanner(stderr)
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for sc.Scan() {
			touch()
			line := stripANSI(strings.TrimSpace(sc.Text()))
			if line == "" {
				continue
			}
			stderrBuf.WriteString(line)
			stderrBuf.WriteByte('\n')
			if isAgentFallbackLine(line) {
				abort("Kiro did not load the sqlmcp agent and would have run its unrestricted default agent (" + line + "). Open Settings > AI and press 'Rewrite agent file', then retry.")
				continue
			}
			if isNoiseLine(line) {
				continue
			}
			safeEmit(Event{Type: "log", Text: line})
		}
	}()
	p := &parser{emit: safeEmit, abort: abort}
	go func() {
		defer wg.Done()
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
		for sc.Scan() {
			touch()
			p.line(sc.Text())
		}
		p.flush()
	}()
	wg.Wait()
	close(done)
	werr := cmd.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	abortMu.Lock()
	reason := abortReason
	abortMu.Unlock()
	if reason != "" {
		prefix := "Sandbox check failed: "
		if strings.HasPrefix(reason, "no output from ") {
			prefix = "The assistant stopped responding: "
		}
		safeEmit(Event{Type: "error", Text: prefix + reason})
		return nil
	}
	if werr != nil {
		code := exitCodeOf(werr)
		var meaningful, raw []string
		for _, l := range strings.Split(stderrBuf.String(), "\n") {
			if l == "" {
				continue
			}
			raw = append(raw, l)
			if !isNoiseLine(l) {
				meaningful = append(meaningful, l)
			}
		}
		msg := strings.TrimSpace(strings.Join(meaningful, "\n"))
		if msg == "" {
			// Kiro can fail with nothing but routine chatter on stderr (a rejected API key
			// exits 1 silently). Show the tail of what it did print plus the likely cause.
			if len(raw) > 4 {
				raw = raw[len(raw)-4:]
			}
			msg = fmt.Sprintf("kiro-cli exited with status %d and no error message. This usually means the Kiro API key was rejected or the session is not authenticated: check Settings > AI, or run `kiro-cli login`.", exitCodeOf(werr))
			if len(raw) > 0 {
				msg += "\n\nLast output:\n" + strings.Join(raw, "\n")
			}
		}
		if p.sawText {
			// Model answered but the CLI exited non-zero (e.g. MCP shutdown warning): keep the answer.
			safeEmit(Event{Type: "log", Text: fmt.Sprintf("kiro-cli exited with code %d: %s", code, firstLine(msg))})
			safeEmit(Event{Type: "done", ExitCode: code})
			return nil
		}
		safeEmit(Event{Type: "error", Text: friendlyError(msg), ExitCode: code})
		return nil
	}
	safeEmit(Event{Type: "done"})
	return nil
}

// isNoiseLine hides Kiro's routine stderr chatter (info logs, Node runtime warnings) from the UI.
func isNoiseLine(line string) bool {
	l := strings.ToLower(line)
	return strings.HasPrefix(l, "[info]") ||
		strings.Contains(l, "experimentalwarning") ||
		strings.Contains(l, "--trace-warnings") ||
		strings.Contains(l, "[krs]") ||
		strings.Contains(l, "kas.server")
}

func exitCodeOf(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

func friendlyError(msg string) string {
	low := strings.ToLower(msg)
	switch {
	case strings.Contains(low, "not logged in"):
		return "Kiro CLI is not logged in. Set a Kiro API key in Settings > AI or run `kiro-cli login`."
	case strings.Contains(low, "invalid api key"), strings.Contains(low, "unauthorized"), strings.Contains(low, "403"):
		return "Kiro rejected the API key. Check it in Settings > AI (keys look like ksk_…)."
	case strings.Contains(low, "executable file not found"):
		return "kiro-cli was not found. Install Kiro CLI or set its path in Settings > AI."
	}
	return msg
}

// ---- ACP stream parsing ----

type parser struct {
	emit    func(Event)
	abort   func(reason string) // optional sandbox guard
	sawText bool
	plain   strings.Builder // fallback when lines are not JSON
	tools   map[string]string
}

func (p *parser) fail(reason string) {
	if p.abort != nil {
		p.abort(reason)
	}
}

// Envelopes seen in the wild:
//   V2: {"jsonrpc":"2.0","method":"session/update","params":{"sessionId":..,"update":{...}}}
//   V3: {"type":"sessionUpdate","data":{"sessionId":..,"update":{...}}}
//       {"type":"runStarted","data":{...}}  {"type":"runFinished","data":{"status":"success","finalText":"..."}}

// line handles one stdout line: JSON (ACP event) or plain text fallback.
func (p *parser) line(raw string) {
	line := strings.TrimSpace(raw)
	if line == "" {
		return
	}
	if !strings.HasPrefix(line, "{") {
		p.plainText(raw)
		return
	}
	var msg map[string]any
	if err := json.Unmarshal([]byte(line), &msg); err != nil {
		p.plainText(raw)
		return
	}
	p.handle(msg)
}

func (p *parser) plainText(raw string) {
	clean := stripANSI(raw)
	if strings.TrimSpace(clean) == "" {
		return
	}
	p.sawText = true
	p.emit(Event{Type: "text", Text: clean + "\n"})
}

func (p *parser) flush() {}

// handle accepts both JSON-RPC envelopes ({"method":"session/update","params":{...}})
// and bare event objects, and reads the ACP "update" payload from either.
func (p *parser) handle(msg map[string]any) {
	if t, _ := msg["type"].(string); t == "runFinished" {
		data, _ := msg["data"].(map[string]any)
		if sid, ok := data["sessionId"].(string); ok && sid != "" {
			p.emit(Event{Type: "session", SessionID: sid})
		}
		status, _ := data["status"].(string)
		if ft, ok := data["finalText"].(string); ok && ft != "" && !p.sawText {
			// Chunks were not streamed (or not recognised): fall back to the final answer.
			p.sawText = true
			p.emit(Event{Type: "text", Text: ft})
		}
		if status != "" && status != "success" && !p.sawText {
			reason, _ := data["stopReason"].(string)
			p.emit(Event{Type: "error", Text: strings.TrimSpace("run " + status + " " + reason)})
		}
		return
	}
	var params map[string]any
	if pm, ok := msg["params"].(map[string]any); ok {
		params = pm
	} else if dm, ok := msg["data"].(map[string]any); ok {
		params = dm
	} else {
		params = msg
	}
	if sid, ok := params["sessionId"].(string); ok && sid != "" {
		p.emit(Event{Type: "session", SessionID: sid})
	}
	update, _ := params["update"].(map[string]any)
	if update == nil {
		if _, ok := params["sessionUpdate"]; ok {
			update = params
		}
	}
	if update == nil {
		// Result envelopes may carry a stop reason or an error.
		if e, ok := msg["error"].(map[string]any); ok {
			if m, ok := e["message"].(string); ok {
				p.emit(Event{Type: "error", Text: m})
			}
		}
		if r, ok := msg["result"].(map[string]any); ok {
			if sid, ok := r["sessionId"].(string); ok && sid != "" {
				p.emit(Event{Type: "session", SessionID: sid})
			}
		}
		if t, ok := msg["type"].(string); ok && (t == "error") {
			if m, ok := msg["message"].(string); ok {
				p.emit(Event{Type: "error", Text: m})
			}
		}
		return
	}
	kind, _ := update["sessionUpdate"].(string)
	switch kind {
	case "agent_message_chunk":
		if txt := contentText(update["content"]); txt != "" {
			p.sawText = true
			p.emit(Event{Type: "text", Text: txt})
		}
	case "agent_thought_chunk":
		if txt := contentText(update["content"]); txt != "" {
			p.emit(Event{Type: "thought", Text: txt})
		}
	case "tool_call":
		id, _ := update["toolCallId"].(string)
		title, _ := update["title"].(string)
		status, _ := update["status"].(string)
		if !IsAllowedTool(title) {
			p.fail(fmt.Sprintf("the model tried to call %q, which is outside the sqlmcp tool set", title))
		}
		if p.tools == nil {
			p.tools = map[string]string{}
		}
		p.tools[id] = title
		p.emit(Event{Type: "tool_call", ToolID: id, Title: title, Status: status, Input: update["rawInput"]})
	case "tool_call_update":
		id, _ := update["toolCallId"].(string)
		title, _ := update["title"].(string)
		if title == "" && p.tools != nil {
			title = p.tools[id]
		}
		status, _ := update["status"].(string)
		out := update["rawOutput"]
		if out == nil {
			if txt := contentText(update["content"]); txt != "" {
				out = txt
			}
		}
		ev := Event{Type: "tool_result", ToolID: id, Title: title, Status: status, Output: out}
		if in := update["rawInput"]; in != nil {
			ev.Input = in
		}
		p.emit(ev)
	case "session_info_update":
		// Mostly telemetry, but Kiro reports non-fatal problems here (e.g. an MCP server that failed to start).
		if meta, ok := update["_meta"].(map[string]any); ok {
			if k, ok := meta["kiro"].(map[string]any); ok {
				if de, ok := k["displayError"].(map[string]any); ok {
					if m, ok := de["message"].(string); ok && m != "" {
						p.emit(Event{Type: "log", Text: "kiro: " + m})
					}
				}
			}
		}
	case "config_option_update":
		// V3 reports the selected agent as the "mode" option. If our agent is not even offered,
		// Kiro rejected the agent file and is running the default agent.
		if opts, ok := update["configOptions"].([]any); ok {
			for _, o := range opts {
				om, _ := o.(map[string]any)
				if om["id"] != "mode" {
					continue
				}
				offered := false
				if list, ok := om["options"].([]any); ok {
					for _, it := range list {
						if m, ok := it.(map[string]any); ok && m["value"] == AgentName {
							offered = true
						}
					}
				}
				if !offered {
					p.fail("Kiro is not running the sqlmcp agent (mode " + fmt.Sprint(om["currentValue"]) + "); the agent file was rejected")
				}
			}
		}
	case "user_message_chunk", "available_commands_update", "current_mode_update":
		// noise for our purposes
	default:
		if kind != "" {
			p.emit(Event{Type: "log", Text: kind})
		}
	}
}

// contentText extracts text from ACP content (a block or a list of blocks).
func contentText(v any) string {
	switch c := v.(type) {
	case map[string]any:
		if t, ok := c["text"].(string); ok {
			return t
		}
		if inner, ok := c["content"]; ok {
			return contentText(inner)
		}
	case []any:
		var b strings.Builder
		for _, el := range c {
			b.WriteString(contentText(el))
		}
		return b.String()
	case string:
		return c
	}
	return ""
}

// stripANSI removes terminal escape sequences and spinner control characters.
func stripANSI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == 0x1b && i+1 < len(s) {
			j := i + 1
			if s[j] == '[' {
				j++
				for j < len(s) && ((s[j] >= '0' && s[j] <= '9') || s[j] == ';' || s[j] == '?') {
					j++
				}
				if j < len(s) {
					j++
				}
				i = j - 1
				continue
			}
			i++
			continue
		}
		if c == '\r' {
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// Drain is a helper for tests: collects events into a slice.
func Drain(events *[]Event) func(Event) {
	return func(e Event) { *events = append(*events, e) }
}

var _ = io.EOF
