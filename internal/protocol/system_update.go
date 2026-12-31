package protocol

import (
	"slices"
	"strings"
)

const (
	systemUpdateOpen  = "<system-update>\n"
	systemUpdateClose = "\n</system-update>"
)

var (
	escapeSystemUpdate   = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	unescapeSystemUpdate = strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">")
)

// AgentSystemUpdate holds decoded text from a standalone history message.
// The caller must recognize the agent and the update's content before editing it.
type AgentSystemUpdate struct {
	Text   string
	object map[string]any
	key    string
}

func (u AgentSystemUpdate) SetText(text string) {
	u.object[u.key] = systemUpdateOpen + escapeSystemUpdate.Replace(text) + systemUpdateClose
}

// The boolean identifies a user text message even when it contains no update.
// A later user message distinguishes an update in history from the current input.
func inspectSystemUpdate(field string, message map[string]any) (AgentSystemUpdate, bool) {
	slot, key := message, "content"
	switch field {
	case "messages":
	case "contents":
		parts, _ := message["parts"].([]any)
		if len(parts) != 1 {
			return AgentSystemUpdate{}, slices.ContainsFunc(parts, isGeminiUserInput)
		}
		slot, _ = parts[0].(map[string]any)
		if len(slot) != 1 {
			return AgentSystemUpdate{}, isGeminiUserInput(parts[0])
		}
		key = "text"
	default:
		return AgentSystemUpdate{}, false
	}
	text, ok := slot[key].(string)
	if !ok {
		if field == "contents" {
			return AgentSystemUpdate{}, isGeminiUserInput(slot)
		}
		blocks, _ := slot[key].([]any)
		return AgentSystemUpdate{}, len(blocks) > 0
	}
	payload, ok := strings.CutPrefix(text, systemUpdateOpen)
	if !ok {
		return AgentSystemUpdate{}, true
	}
	payload, ok = strings.CutSuffix(payload, systemUpdateClose)
	if !ok {
		return AgentSystemUpdate{}, true
	}
	decoded := unescapeSystemUpdate.Replace(payload)
	if escapeSystemUpdate.Replace(decoded) != payload {
		return AgentSystemUpdate{}, true
	}
	return AgentSystemUpdate{Text: decoded, object: slot, key: key}, true
}

func isGeminiUserInput(value any) bool {
	part, _ := value.(map[string]any)
	for _, key := range []string{"text", "inlineData", "inline_data", "fileData", "file_data"} {
		if _, ok := part[key]; ok {
			return true
		}
	}
	return false
}
