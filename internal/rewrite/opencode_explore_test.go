package rewrite

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/yurhett/antigravity-prompt-bridge/internal/config"
	"github.com/yurhett/antigravity-prompt-bridge/internal/protocol"
)

func TestSessionMoveStrongFingerprint(t *testing.T) {
	for _, sample := range []struct {
		system string
		match  bool
	}{
		{sessionMovePath, true},
		{"Use `tools.opencode.session_move`.", true},
		{"  - tools.opencode.session_move({", true},
		{"Workspace root folder: /work\nCall tools.opencode.session_move()", true},
		{"tools.opencode.session_move_next tools.opencode.session_move.extra other.tools.opencode.session_move", false},
		{"Example: `tools.opencode.session_move`", false},
		{"\x60\x60\x60js\ntools.opencode.session_move({})\n\x60\x60\x60", false},
		{"> Call tools.opencode.session_move.", false},
		{"Read /tmp/tools.opencode.session_move", false},
		{"See \"tools.opencode.session_move\".", false},
		{"You are a file search specialist. You excel at thoroughly navigating and exploring codebases.", false},
	} {
		raw, _ := json.Marshal(map[string]any{"messages": []any{
			map[string]any{"role": "developer", "content": sample.system},
			map[string]any{"role": "user", "content": sessionMovePath},
			map[string]any{"role": "tool", "content": sessionMovePath},
		}})
		result, err := Request(raw, config.Default(), "openai")
		if err != nil || len(result.Families) > 0 {
			t.Fatalf("%q: %v %v", sample.system, result.Families, err)
		}
		if sample.match {
			if result.Reject == nil || result.Reject.Code != RejectUnidentified || !strings.Contains(result.Reject.Message, "opencode/session-move") {
				t.Errorf("%q: missing strong fingerprint: %+v", sample.system, result.Reject)
			}
		} else if result.Reject != nil || len(result.Fingerprints) > 0 || !strings.Contains(string(result.Body), sessionMovePath) {
			t.Errorf("%q: false positive or edited user content: %+v", sample.system, result.Reject)
		}
	}
}

func TestExploreSessionMoveAcrossProtocols(t *testing.T) {
	const lane = "opencode-v2-explore"
	identity := traceFragment(lane, "identity")
	hint := traceFragment(lane, "worktree")
	empty := traceFragment(lane, "empty_catalog")
	const constraint = "Shell commands MUST be read-only."
	for _, format := range traceProtocols {
		for _, tc := range []struct {
			catalog  string
			declared bool
		}{
			{empty, false},
			{"- tools.read(): Promise<{}>", false},
			{"- tools.opencode.session_move({ directory: string }): Promise<{}>", true},
		} {
			body := projectTraceRequest(format, []string{identity + "\n" + constraint, tc.catalog + "\nWorkspace root folder: /work", hint}, []protocol.AgentToolDeclaration{recordedTraceTool(lane)})
			raw, _ := json.Marshal(body)
			cfg := config.Default()
			cfg.BrandGuard = config.GuardStrict
			result, err := Request(raw, cfg, format)
			if err != nil || result.Reject != nil || len(result.Families) != 1 || result.Families[0] != "OpenCode" || len(result.Coverage) != 0 {
				t.Fatalf("%s: %v %v %+v", format, err, result.Families, result.Reject)
			}
			text := string(result.Body)
			if strings.Contains(text, sessionMovePath) || strings.Contains(text, "When you create a worktree") != tc.declared ||
				strings.Contains(text, "tools.antigravity.session_move") != tc.declared || !strings.Contains(text, identity) ||
				!strings.Contains(text, constraint) || !strings.Contains(text, traceUserText) || strings.Count(text, nativeAntigravityIdentity) != 1 {
				t.Fatalf("%s: unexpected rewrite: %s", format, text)
			}
			if format == "gemini" {
				bridged, moved := BridgeNativeSystemPrompt(result.Body)
				if !moved || strings.Contains(string(bridged), sessionMovePath) || !strings.Contains(string(bridged), constraint) {
					t.Fatalf("native: %s", bridged)
				}
			}
		}
	}
}

func TestSessionMoveCoverageAndDrift(t *testing.T) {
	const lane = "opencode-v2-explore"
	hint := traceFragment(lane, "worktree")
	identity := traceFragment(lane, "identity")
	empty := traceFragment(lane, "empty_catalog")
	for _, tc := range []struct {
		system     []string
		execute    bool
		code, rule string
	}{
		{[]string{identity, hint}, true, RejectCoverageGap, "adapter:opencode-code-mode"},
		{[]string{identity, empty, hint}, false, RejectUnidentified, ""},
		{[]string{"You search files.", empty, hint}, true, RejectUnidentified, ""},
		{[]string{identity, empty, hint + "\nCall `tools.opencode.session_move`."}, true, RejectCoverageGap, "adapter:opencode-code-mode/session-move (1/2)"},
		{[]string{"You are OpenCode. Use tools.opencode.session_move. /tmp/opencode"}, false, RejectCoverageGap, "adapter:opencode-code-mode/session-move (0/1)"},
	} {
		var tools []protocol.AgentToolDeclaration
		if tc.execute {
			tools = append(tools, recordedTraceTool(lane))
		}
		raw, _ := json.Marshal(projectTraceRequest("gemini", tc.system, tools))
		r, err := Request(raw, config.Default(), "gemini")
		if err != nil || r.Reject == nil || r.Reject.Code != tc.code || !strings.Contains(r.Reject.Message, tc.rule) {
			t.Errorf("%q: %v %+v", tc.system, err, r.Reject)
		}
	}
}
