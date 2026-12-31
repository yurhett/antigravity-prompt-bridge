package rewrite

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/yurhett/antigravity-prompt-bridge/internal/protocol"
)

// Each family can match through its original features, a complete tool set,
// or a distinctive system reference. No version strings or scores are used.
//
//go:embed assets/agent-fingerprints.json
var agentFingerprintJSON []byte

type fingerprintFeature struct {
	ID string `json:"id"`
	// Kind "text": Text occurs in a system/developer instruction.
	// Kind "tool": a declared tool named Tool, with parameter Parameter when set.
	Kind      string `json:"kind"`
	Text      string `json:"text,omitempty"`
	Tool      string `json:"tool,omitempty"`
	Parameter string `json:"parameter,omitempty"`
	// Source is the recorded request the feature was taken from; Why says
	// why no other Agent or helper request carries it.
	Source string `json:"source"`
	Why    string `json:"why"`
}

type agentFingerprint struct {
	Family           string               `json:"family"`
	Features         []fingerprintFeature `json:"features"`
	ToolSets         []fingerprintToolSet `json:"tool_sets,omitempty"`
	StrongReferences []strongReference    `json:"strong_references,omitempty"`
}

// A set is one feature. Generic tool names or incomplete sets are not
// individually diagnostic. All parameters of a tool must occur together.
type fingerprintToolSet struct {
	ID, Source, Why string
	Strings         map[string][]string `json:"strings"`
}

func (set fingerprintToolSet) matches(tools []protocol.AgentToolDeclaration) bool {
	for name, keys := range set.Strings {
		found := slices.ContainsFunc(tools, func(tool protocol.AgentToolDeclaration) bool {
			if tool.Namespace != "" || tool.Name != name {
				return false
			}
			for _, key := range keys {
				if !hasStringParameter(tool, key) {
					return false
				}
			}
			return true
		})
		if !found {
			return false
		}
	}
	return true
}

type strongReference struct {
	ID, Text, Rule, Source, Why string
}

// Match complete tool paths, including inline Markdown identifiers. Quoted
// documentation, code fences, commands and filesystem paths are not evidence.
func referenceCount(text, path string) int {
	if !strings.Contains(text, path) {
		return 0
	}
	p := agentPromptProtection(text)
	n := 0
	for _, hit := range toolReferenceToken.FindAllStringIndex(text, -1) {
		start, end := hit[0], hit[1]
		if text[start:end] != path || p.protectedBlock(start, end) ||
			!p.allowsReference(text, start, end, true, strings.HasPrefix(text[end:], "(")) {
			continue
		}
		if token, _ := brandPathToken(text, start, end); !protectedBrandReference(token) {
			n++
		}
	}
	return n
}

func hasSystemReference(system []string, path string) bool {
	for _, text := range system {
		if referenceCount(text, path) > 0 {
			return true
		}
	}
	return false
}

// Identified requests skip the unidentified guard. Check the same narrow
// references on both sides of each system-field rewrite, before native bridging.
func checkStrongReferences(c *coverageCounter, before, after string) {
	for _, fingerprint := range agentFingerprints {
		for _, ref := range fingerprint.StrongReferences {
			n := referenceCount(before, ref.Text)
			if n > 0 {
				c.expect(ref.Rule, n, CoverageGap)
				c.hit(ref.Rule, n-referenceCount(after, ref.Text))
			}
		}
	}
}

var agentFingerprints = func() []agentFingerprint {
	var fingerprints []agentFingerprint
	if err := json.Unmarshal(agentFingerprintJSON, &fingerprints); err != nil {
		panic(err)
	}
	for _, f := range fingerprints {
		if len(f.Features) < 2 {
			panic(fmt.Sprintf("Agent fingerprint %s needs at least two baseline features", f.Family))
		}
		for _, set := range f.ToolSets {
			if set.ID == "" || set.Source == "" || set.Why == "" || len(set.Strings) < 2 {
				panic(fmt.Sprintf("invalid tool set %s/%s", f.Family, set.ID))
			}
			for name, keys := range set.Strings {
				if name == "" || len(keys) == 0 || slices.Contains(keys, "") {
					panic(fmt.Sprintf("invalid tool contract %s/%s", f.Family, set.ID))
				}
			}
		}
		for _, ref := range f.StrongReferences {
			if ref.ID == "" || ref.Text == "" || ref.Rule == "" || ref.Source == "" || ref.Why == "" {
				panic(fmt.Sprintf("invalid strong reference %s/%s", f.Family, ref.ID))
			}
		}
		for _, feature := range f.Features {
			if feature.ID == "" || feature.Kind == "text" && feature.Text == "" || feature.Kind == "tool" && feature.Tool == "" ||
				feature.Kind != "text" && feature.Kind != "tool" {
				panic(fmt.Sprintf("invalid Agent fingerprint feature %s/%s", f.Family, feature.ID))
			}
		}
	}
	return fingerprints
}()

// FingerprintMatch lists the features of one Agent found in a request.
type FingerprintMatch struct {
	Family   string   `json:"family"`
	Features []string `json:"features"`
	Complete bool     `json:"complete"`
}

func (f fingerprintFeature) matches(view protocol.AgentRequestView) bool {
	switch f.Kind {
	case "text":
		for _, text := range view.System {
			if strings.Contains(text, f.Text) {
				return true
			}
		}
	case "tool":
		for _, tool := range view.Tools {
			if tool.Name != f.Tool {
				continue
			}
			if f.Parameter == "" {
				return true
			}
			properties, _ := tool.Schema["properties"].(map[string]any)
			if _, ok := properties[f.Parameter]; ok {
				return true
			}
		}
	}
	return false
}

// matchFingerprints returns every Agent with at least one matching feature.
func matchFingerprints(view protocol.AgentRequestView) []FingerprintMatch {
	var out []FingerprintMatch
	for _, fingerprint := range agentFingerprints {
		var hits []string
		for _, feature := range fingerprint.Features {
			if feature.matches(view) {
				hits = append(hits, feature.ID)
			}
		}
		complete := len(hits) == len(fingerprint.Features)
		for _, set := range fingerprint.ToolSets {
			if set.matches(view.Tools) {
				hits = append(hits, set.ID)
				complete = true
			}
		}
		for _, ref := range fingerprint.StrongReferences {
			if hasSystemReference(view.System, ref.Text) {
				hits = append(hits, ref.ID)
				complete = true
			}
		}
		if len(hits) > 0 {
			out = append(out, FingerprintMatch{Family: fingerprint.Family, Features: hits, Complete: complete})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Family < out[j].Family })
	return out
}
