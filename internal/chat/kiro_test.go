package chat

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// encodeFrame builds one AWS event-stream message the way the service does, so the decoder
// is tested against real framing rather than its own output format.
func encodeFrame(t *testing.T, headers map[string]string, payload []byte) []byte {
	t.Helper()
	var h bytes.Buffer
	for name, val := range headers {
		h.WriteByte(byte(len(name)))
		h.WriteString(name)
		h.WriteByte(7) // string
		_ = binary.Write(&h, binary.BigEndian, uint16(len(val)))
		h.WriteString(val)
	}
	total := uint32(12 + h.Len() + len(payload) + 4)
	var out bytes.Buffer
	_ = binary.Write(&out, binary.BigEndian, total)
	_ = binary.Write(&out, binary.BigEndian, uint32(h.Len()))
	_ = binary.Write(&out, binary.BigEndian, crc32.ChecksumIEEE(out.Bytes()))
	out.Write(h.Bytes())
	out.Write(payload)
	_ = binary.Write(&out, binary.BigEndian, crc32.ChecksumIEEE(out.Bytes()))
	return out.Bytes()
}

func TestDecodeEventStream(t *testing.T) {
	var stream bytes.Buffer
	stream.Write(encodeFrame(t, map[string]string{":event-type": "assistantResponseEvent"}, []byte(`{"content":"Hello "}`)))
	stream.Write(encodeFrame(t, map[string]string{":event-type": "assistantResponseEvent"}, []byte(`{"content":"world"}`)))
	stream.Write(encodeFrame(t, map[string]string{":event-type": "toolUseEvent"}, []byte(`{"toolUseId":"t1","name":"list_tables","input":"{\"connection_id\":"}`)))
	stream.Write(encodeFrame(t, map[string]string{":event-type": "toolUseEvent"}, []byte(`{"toolUseId":"t1","input":"\"c1\"}","stop":true}`)))

	var text strings.Builder
	var tools int
	var input strings.Builder
	err := decodeEventStream(&stream, func(m esMessage) error {
		switch m.Headers[":event-type"] {
		case "assistantResponseEvent":
			var p struct{ Content string }
			_ = json.Unmarshal(m.Payload, &p)
			text.WriteString(p.Content)
		case "toolUseEvent":
			tools++
			var p struct{ Input string }
			_ = json.Unmarshal(m.Payload, &p)
			input.WriteString(p.Input)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if text.String() != "Hello world" {
		t.Errorf("text=%q", text.String())
	}
	if tools != 2 {
		t.Errorf("tool events=%d", tools)
	}
	// The streamed pieces must reassemble into valid JSON arguments.
	args := parseToolInput(input.String())
	if args["connection_id"] != "c1" {
		t.Errorf("args=%v", args)
	}
}

// A frame split across reads must still decode (the service sends 1 KB chunks).
func TestDecodeEventStreamPartialReads(t *testing.T) {
	frame := encodeFrame(t, map[string]string{":event-type": "assistantResponseEvent"}, []byte(`{"content":"chunked"}`))
	r := &chunkReader{data: frame, size: 7}
	var got string
	if err := decodeEventStream(r, func(m esMessage) error {
		var p struct{ Content string }
		_ = json.Unmarshal(m.Payload, &p)
		got = p.Content
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got != "chunked" {
		t.Errorf("got %q", got)
	}
}

type chunkReader struct {
	data []byte
	size int
}

func (c *chunkReader) Read(p []byte) (int, error) {
	if len(c.data) == 0 {
		return 0, io.EOF
	}
	n := c.size
	if n > len(c.data) {
		n = len(c.data)
	}
	if n > len(p) {
		n = len(p)
	}
	copy(p, c.data[:n])
	c.data = c.data[n:]
	return n, nil
}

func TestTokenSelection(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cache := filepath.Join(home, ".aws", "sso", "cache")
	if err := os.MkdirAll(cache, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name string, v map[string]any) {
		b, _ := json.Marshal(v)
		if err := os.WriteFile(filepath.Join(cache, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, ".aws", "config"),
		[]byte("[sso-session corp]\nsso_start_url=https://corp.awsapps.com/start\nsso_region=ap-southeast-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	soon := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339Nano)
	past := time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339Nano)

	write("unrelated.json", map[string]any{"accessToken": "x", "expiresAt": soon, "startUrl": "https://other.example/start"})
	write("scoped-old.json", map[string]any{"accessToken": "old", "expiresAt": past, "scopes": []string{"codewhisperer:conversations"}, "refreshToken": "r"})
	write("byurl-new.json", map[string]any{"accessToken": "new", "expiresAt": soon, "startUrl": "https://corp.awsapps.com/start", "region": "ap-southeast-1"})

	tok, err := freshestToken()
	if err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken != "new" {
		t.Errorf("picked %q; the newest start-url match should win (scopes are absent on the token Kiro renews)", tok.AccessToken)
	}
	if tok.expired() {
		t.Error("a token valid for two hours must not count as expired")
	}
	if got := ssoRegion(); got != "ap-southeast-1" {
		t.Errorf("sso region %q — refreshing in the wrong region returns a bare 400", got)
	}
	if got := ssoSessionFlag(); got != " --sso-session corp" {
		t.Errorf("session flag %q", got)
	}

	// With only an expired token present, the error must say what to do.
	_ = os.Remove(filepath.Join(cache, "byurl-new.json"))
	tok, err = freshestToken()
	if err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken != "old" || !tok.expired() {
		t.Errorf("expected the expired scoped token, got %+v", tok.AccessToken)
	}
	_ = os.Remove(filepath.Join(cache, "scoped-old.json"))
	if _, err = freshestToken(); err == nil || !strings.Contains(err.Error(), "sign in") {
		t.Errorf("unhelpful error: %v", err)
	}
}

func TestParseToolInput(t *testing.T) {
	if got := parseToolInput(`{"a":1}`); got["a"] != float64(1) {
		t.Errorf("got %v", got)
	}
	for _, bad := range []string{"", "   ", "not json", "{"} {
		if got := parseToolInput(bad); len(got) != 0 {
			t.Errorf("%q -> %v, want empty", bad, got)
		}
	}
}
