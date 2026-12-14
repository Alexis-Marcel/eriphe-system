package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The real Claude Code goes through the model guard: it takes the task's
// authority, its calls are read and let through, and what its own web
// search asks of the provider is not. No account, no network: the provider
// is this test's. ERIPHE_LIVE_CLAUDE=1, with claude in the PATH.
func TestClaudeGuardLive(t *testing.T) {
	if os.Getenv("ERIPHE_LIVE_CLAUDE") == "" {
		t.Skip("ERIPHE_LIVE_CLAUDE not set")
	}
	answer := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/v1/messages" {
			http.NotFound(w, r)
			return
		}
		var call struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		json.Unmarshal(body, &call)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, e := range []string{
			`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"` + call.Model + `","content":[],"stop_reason":null,"usage":{"input_tokens":1,"output_tokens":1}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"through the guard"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`,
			`{"type":"message_stop"}`,
		} {
			var typ struct{ Type string }
			json.Unmarshal([]byte(e), &typ)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typ.Type, e)
		}
	}
	for _, key := range []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN"} {
		g := newGuardedRelay(t, EgressRule{Closed: true, Model: &EgressModel{Host: "api.anthropic.com", API: apiAnthropic, KeyEnv: key}}, answer)
		g.relay.modelKey = "sk-ant-api03-not-a-key"
		dir := t.TempDir()
		ca := filepath.Join(dir, "ca.pem")
		os.WriteFile(ca, g.relay.ca.pem, 0o600)
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "claude", "-p", "say hello", "--output-format", "json")
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "CLAUDE_CONFIG_DIR=" + dir, key + "=" + g.relay.modelKey,
			"HTTPS_PROXY=" + g.proxy, "HTTP_PROXY=" + g.proxy, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "DISABLE_AUTOUPDATER=1"}
		for _, v := range accessCAVars {
			cmd.Env = append(cmd.Env, v+"="+ca)
		}
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "through the guard") {
			t.Errorf("%s: %v\n%s", key, err, out)
		}
		for _, r := range g.got() {
			t.Logf("%s: reached the provider: %s %s", key, r.Method, r.URL.Path)
		}
	}
}
