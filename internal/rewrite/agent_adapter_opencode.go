package rewrite

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/dop251/goja/ast"

	"github.com/yurhett/antigravity-prompt-bridge/internal/protocol"
)

type openCodeAdapter struct{}

func (openCodeAdapter) ID() string { return "opencode-code-mode" }

// Match decides by structure alone: an `execute` tool that takes a `code`
// string, and system text that declares static `tools.*` members as list
// items. Headings and descriptions change between OpenCode releases (the
// catalog heading went from "## Code Mode tools (call only inside `execute`)"
// to "## Available tools"), so no wording is a condition.
func (openCodeAdapter) Match(v protocol.AgentRequestView) bool {
	if !hasCodeModeExecute(v.Tools) {
		return false
	}
	for _, s := range v.System {
		if len(codeModeDeclarations(s)) > 0 {
			return true
		}
	}
	return false
}

func (openCodeAdapter) Declared(v protocol.AgentRequestView) bool { return hasCodeModeExecute(v.Tools) }

func isCodeModeExecute(tool protocol.AgentToolDeclaration) bool {
	return tool.Name == "execute" && hasStringParameter(tool, "code")
}

func hasCodeModeExecute(tools []protocol.AgentToolDeclaration) bool {
	for _, tool := range tools {
		if isCodeModeExecute(tool) {
			return true
		}
	}
	return false
}

// codeModeDeclarations returns the path span of every catalog entry such as
// "  - tools.opencode.worktree_list(): Promise<{}>". Entries inside code
// fences, quotes and examples are documentation, not the catalog.
func codeModeDeclarations(text string) []textRange {
	if !strings.Contains(text, "tools") {
		return nil
	}
	var out []textRange
	var protection *promptProtection
	for _, m := range codeModeDeclaration.FindAllStringSubmatchIndex(text, -1) {
		if protection == nil {
			p := agentPromptProtection(text)
			protection = &p
		}
		if !protection.protectedBlock(m[2], m[3]) {
			out = append(out, textRange{m[2], m[3]})
		}
	}
	return out
}

// codeModeGroupLabel matches a group label immediately above its first tool.
var codeModeGroupLabel = regexp.MustCompile(`(?m)^[\t ]*-[\t ]+([A-Za-z_$][A-Za-z0-9_$]*)[\t ]+\(\d+[\t ]+tools?\b[^\n]*\r?\n[\t ]*-[\t ]+(` + codeModePathPattern + `)[\t ]*\(`)

func codeModeGroupLabels(text string) []textRange {
	if !strings.Contains(text, "tools") {
		return nil
	}
	var out []textRange
	var protection *promptProtection
	for _, m := range codeModeGroupLabel.FindAllStringSubmatchIndex(text, -1) {
		if protection == nil {
			p := agentPromptProtection(text)
			protection = &p
		}
		if protection.protectedBlock(m[2], m[3]) {
			continue
		}
		parts, err := staticCodeToolPath(text[m[4]:m[5]])
		if err == nil && len(parts) > 1 && parts[0].name == text[m[2]:m[3]] {
			out = append(out, textRange{m[2], m[3]})
		}
	}
	return out
}

type codeToolCatalog struct {
	client, upstream map[string]*codeToolEntry
}

// Both spellings share the same entry and its children. A tool is a leaf.
type codeToolEntry struct {
	client, upstream string
	children         codeToolCatalog
	tool             bool
}

func (e *codeToolEntry) name(reverse bool) string {
	if reverse {
		return e.client
	}
	return e.upstream
}

func (c *codeToolCatalog) entry(name string, reverse bool) *codeToolEntry {
	if reverse {
		return c.upstream[name]
	}
	return c.client[name]
}

func (c *codeToolCatalog) register(parts []jsMember, profile *agentProfile) error {
	for i, member := range parts {
		name, alias := member.name, profile.aliasName(member.name)
		entry := c.client[name]
		if entry == nil {
			if c.upstream[alias] != nil {
				return fmt.Errorf("Code Mode tool path alias %q is ambiguous", alias)
			}
			if c.client == nil {
				c.client = make(map[string]*codeToolEntry)
				c.upstream = make(map[string]*codeToolEntry)
			}
			entry = &codeToolEntry{client: name, upstream: alias, tool: i == len(parts)-1}
			c.client[name], c.upstream[alias] = entry, entry
		}
		if entry.tool != (i == len(parts)-1) {
			return fmt.Errorf("Code Mode tool path overlaps an ambiguous namespace at %q", name)
		}
		c = &entry.children
	}
	return nil
}

func (c *codeToolCatalog) match(parts []jsMember, reverse bool) []*codeToolEntry {
	var matches []*codeToolEntry
	for _, member := range parts {
		entry := c.entry(member.name, reverse)
		if entry == nil {
			break
		}
		matches = append(matches, entry)
		c = &entry.children
	}
	return matches
}

func isCompleteCodeToolPath(matches []*codeToolEntry, parts []jsMember) bool {
	return len(matches) == len(parts) && len(matches) > 0 && matches[len(matches)-1].tool
}

type openCodePlan struct {
	catalog                    codeToolCatalog
	remainingPaths             map[string]int
	pathsExpected, pathsMapped int
	labelsFound, labelsMapped  int
}

func (p *openCodePlan) Claims() []string {
	return []string{"tool:execute/code", "opencode-code-mode/catalog-paths"}
}

func (p *openCodePlan) SystemIdentifier(path string) (string, bool) {
	if !strings.HasPrefix(path, "tools.") && !strings.HasPrefix(path, "tools[") {
		return path, false
	}
	return p.rewriteCatalogPath(path)
}

func (p *openCodePlan) rewriteCatalogPath(path string) (string, bool) {
	parts, err := staticCodeToolPath(path)
	if err != nil {
		return path, false
	}
	matches := p.catalog.match(parts, false)
	if !isCompleteCodeToolPath(matches, parts) {
		return path, false
	}
	var edits []promptEdit
	for i, entry := range matches {
		part := parts[i]
		if entry.upstream == part.name {
			continue
		}
		const offset = 1 + len(jsWrapper) + len(staticCodeToolPathPrefix)
		start, end := int(part.node.Idx0())-offset, int(part.node.Idx1())-offset
		replacement := entry.upstream
		if part.literal {
			raw, _ := json.Marshal(replacement)
			replacement = string(raw)
			if path[start] == '\'' {
				replacement = "'" + strings.ReplaceAll(replacement[1:len(replacement)-1], "'", `\'`) + "'"
			}
		}
		edits = append(edits, promptEdit{start, end, replacement})
	}
	return applyPromptEdits(path, edits), true
}

const (
	codeModeLabelRule = "adapter:opencode-code-mode/group-labels"
	codeModePathRule  = "adapter:opencode-code-mode/catalog-paths"
)

// SystemEdits applies the same mapping to the catalog entries and their labels.
func (p *openCodePlan) SystemEdits(text string) []promptEdit {
	var edits []promptEdit
	for _, declaration := range codeModeDeclarations(text) {
		path := text[declaration.start:declaration.end]
		if alias, ok := p.rewriteCatalogPath(path); ok {
			if p.remainingPaths[path] > 0 {
				p.remainingPaths[path]--
				p.pathsMapped++
			}
			if alias != path {
				edits = append(edits, promptEdit{declaration.start, declaration.end, alias})
			}
		}
	}
	labels := codeModeGroupLabels(text)
	p.labelsFound += len(labels)
	for _, label := range labels {
		name := text[label.start:label.end]
		if alias, ok := p.namespace(name, false); ok {
			p.labelsMapped++
			if alias != name {
				edits = append(edits, promptEdit{label.start, label.end, alias})
			}
		}
	}
	return edits
}

func (p *openCodePlan) Coverage() []CoverageCheck {
	var checks []CoverageCheck
	if p.pathsExpected > 0 {
		checks = append(checks, CoverageCheck{Rule: codeModePathRule, Expected: p.pathsExpected, Hits: p.pathsMapped, Level: CoverageGap})
	}
	if p.labelsFound > 0 {
		checks = append(checks, CoverageCheck{Rule: codeModeLabelRule, Expected: p.labelsFound, Hits: p.labelsMapped, Level: CoverageGap})
	}
	return checks
}

func openCodeSystemKeep(text string, _ promptProtection) ([]promptEdit, []textRange) {
	return nil, codeModeGroupLabels(text)
}

func (p *openCodePlan) namespace(name string, reverse bool) (string, bool) {
	entry := p.catalog.entry(name, reverse)
	if entry == nil || entry.tool {
		return "", false
	}
	return entry.name(reverse), true
}

const codeModePathPattern = `tools(?:\.[A-Za-z_$][A-Za-z0-9_$]*|\["(?:[^"\\\r\n]|\\[^\r\n])*"\]|\['(?:[^'\\\r\n]|\\[^\r\n])*'\])+`

var codeModeDeclaration = regexp.MustCompile(`(?m)^[\t ]*-[\t ]+(` + codeModePathPattern + `)[\t ]*\(`)

const staticCodeToolPathPrefix = "return "

func staticCodeToolPath(path string) ([]jsMember, error) {
	a, err := parseAgentJavaScript(staticCodeToolPathPrefix + path + ";")
	if err != nil {
		return nil, err
	}
	if len(a.function.Body.List) != 1 {
		return nil, fmt.Errorf("invalid catalog tool path")
	}
	r, ok := a.function.Body.List[0].(*ast.ReturnStatement)
	if !ok {
		return nil, fmt.Errorf("invalid catalog tool path")
	}
	parts, root, static := jsToolMembers(r.Argument)
	if !static || root == nil || root.Name.String() != "tools" || len(parts) == 0 {
		return nil, fmt.Errorf("invalid catalog tool path")
	}
	for _, part := range parts {
		if part.name == "" {
			return nil, fmt.Errorf("invalid empty catalog tool member")
		}
	}
	return parts, nil
}

func (openCodeAdapter) BuildPlan(v protocol.AgentRequestView, profile *agentProfile) (AgentAdapterPlan, error) {
	if !hasCodeModeExecute(v.Tools) {
		return nil, fmt.Errorf("OpenCode Code Mode execute schema is unsupported")
	}
	p := &openCodePlan{remainingPaths: make(map[string]int)}
	for _, text := range v.System {
		for _, declaration := range codeModeDeclarations(text) {
			path := text[declaration.start:declaration.end]
			parts, err := staticCodeToolPath(path)
			if err != nil {
				return nil, err
			}
			if err := p.catalog.register(parts, profile); err != nil {
				return nil, err
			}
			p.remainingPaths[path]++
			p.pathsExpected++
		}
	}
	if p.pathsExpected == 0 {
		return nil, fmt.Errorf("OpenCode Code Mode catalog has no supported declarations")
	}
	// Dynamic discovery can add names only through a proven search-return slot.
	proofs, err := p.catalogProofs(v)
	if err != nil {
		return nil, err
	}
	for _, r := range v.Results {
		if proof := proofs[r.ID]; proof != nil {
			_, _, err := mapCatalogEnvelope(r.Object[r.ValueKey], proof, func(item map[string]any) (bool, error) {
				path, _ := item["path"].(string)
				if path == "" {
					return false, nil
				}
				parts, err := staticCodeToolPath(path)
				if err != nil {
					return false, err
				}
				client := p.catalog.match(parts, false)
				if isCompleteCodeToolPath(client, parts) {
					return false, nil
				}
				// An already-aliased path (or namespace) can appear in replayed history.
				upstream := p.catalog.match(parts, true)
				for i, entry := range upstream {
					if i >= len(client) && entry.client != entry.upstream {
						return false, nil
					}
				}
				return false, p.catalog.register(parts, profile)
			})
			if err != nil {
				return nil, err
			}
		}
	}
	return p, nil
}
func (p *openCodePlan) catalogProofs(v protocol.AgentRequestView) (map[string]*catalogProjection, error) {
	proofs := map[string]*catalogProjection{}
	for _, c := range v.Calls {
		if c.Name() != "execute" {
			continue
		}
		var analysis *jsAnalysis
		_, err := transformCallCode(c, func(code string) (string, error) {
			var err error
			analysis, err = parseAgentJavaScript(code)
			return code, err
		})
		if err != nil {
			return nil, err
		}
		if c.ID != "" {
			if projection := analysis.catalogProjection(); projection != nil {
				if _, exists := proofs[c.ID]; exists {
					return nil, fmt.Errorf("duplicate catalog call ID")
				}
				proofs[c.ID] = projection
			}
		}
	}
	return proofs, nil
}
func (p *openCodePlan) RewriteRequest(v protocol.AgentRequestView) (bool, error) {
	proofs, err := p.catalogProofs(v)
	if err != nil {
		return false, err
	}
	changed := false
	for _, c := range v.Calls {
		if c.Name() != "execute" {
			continue
		}
		did, err := transformCallCode(c, func(code string) (string, error) {
			a, e := parseAgentJavaScript(code)
			if e != nil {
				return "", e
			}
			return a.rewrite(p, false)
		})
		if err != nil {
			return false, err
		}
		changed = changed || did
	}
	for _, r := range v.Results {
		if proof := proofs[r.ID]; proof != nil {
			next, did, err := mapCatalogEnvelope(r.Object[r.ValueKey], proof, func(item map[string]any) (bool, error) {
				path, _ := item["path"].(string)
				if path == "" {
					return false, nil
				}
				next, _ := p.rewriteCatalogPath(path)
				if next != path {
					item["path"] = next
					return true, nil
				}
				return false, nil
			})
			if err != nil {
				return false, err
			}
			if did {
				r.Object[r.ValueKey] = next
				changed = true
			}
		}
	}
	return changed, nil
}
func (p *openCodePlan) RestoreCall(c protocol.AgentToolCall) error {
	if c.Name() != "execute" {
		return nil
	}
	_, err := transformCallCode(c, func(code string) (string, error) {
		a, e := parseAgentJavaScript(code)
		if e != nil {
			return "", e
		}
		return a.rewrite(p, true)
	})
	return err
}

// Only proven return projections are inspected; wrappers here are protocol/tool
// encoding envelopes, not arbitrary recursion through result data.
func mapCatalogEnvelope(value any, projection *catalogProjection, visit func(map[string]any) (bool, error)) (any, bool, error) {
	var apply func(any, *catalogProjection) (bool, error)
	apply = func(v any, p *catalogProjection) (bool, error) {
		if p == nil {
			return false, nil
		}
		changed := false
		if p.Leaf {
			obj, ok := v.(map[string]any)
			if !ok {
				return false, nil
			}
			items, ok := obj["items"].([]any)
			if !ok {
				return false, nil
			}
			if _, ok := obj["remaining"]; !ok {
				return false, nil
			}
			if _, ok := obj["next"]; !ok {
				return false, nil
			}
			for _, v := range items {
				item, ok := v.(map[string]any)
				if !ok {
					continue
				}
				if _, ok := item["path"].(string); !ok {
					continue
				}
				did, e := visit(item)
				if e != nil {
					return false, e
				}
				changed = changed || did
			}
			return changed, nil
		}
		if obj, ok := v.(map[string]any); ok {
			for key, child := range p.Fields {
				did, e := apply(obj[key], child)
				if e != nil {
					return false, e
				}
				changed = changed || did
			}
		}
		if arr, ok := v.([]any); ok {
			for i, child := range p.Elements {
				if i < len(arr) {
					did, e := apply(arr[i], child)
					if e != nil {
						return false, e
					}
					changed = changed || did
				}
			}
		}
		return changed, nil
	}
	var envelope func(any, int) (any, bool, error)
	envelope = func(v any, depth int) (any, bool, error) {
		if depth > 5 {
			return v, false, nil
		}
		if raw, ok := v.(string); ok {
			decoded, err := protocol.DecodeJSON([]byte(raw))
			if err != nil {
				return v, false, nil
			}
			next, did, err := envelope(decoded, depth+1)
			if err != nil || !did {
				return v, did, err
			}
			b, _ := json.Marshal(next)
			return string(b), true, nil
		}
		did, err := apply(v, projection)
		if err != nil || did {
			return v, did, err
		}
		if obj, ok := v.(map[string]any); ok {
			for _, key := range []string{"output", "result", "content"} {
				if x, exists := obj[key]; exists {
					next, did, err := envelope(x, depth+1)
					if err != nil {
						return v, false, err
					}
					if did {
						obj[key] = next
						return v, true, nil
					}
				}
			}
		}
		if arr, ok := v.([]any); ok && len(arr) == 1 {
			if block, ok := arr[0].(map[string]any); ok && block["type"] == "text" {
				next, did, err := envelope(block["text"], depth+1)
				if did {
					block["text"] = next
				}
				return v, did, err
			}
		}
		return v, false, nil
	}
	return envelope(value, 0)
}
