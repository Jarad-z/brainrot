package service

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// TemplateManifest is the frozen, immutable snapshot stored in
// project_template_version.manifest. Secrets (custom_env, mcp_config) are NEVER
// serialized — the lowercase fields hold them only transiently during build and
// are dropped by CanonicalManifestBytes (they have no json tag).
type TemplateManifest struct {
	Schema  int             `json:"schema"`
	Project ManifestProject `json:"project"`
	Cards   []ManifestCard  `json:"cards"`
	Agents  []ManifestAgent `json:"agents"`
}

type ManifestProject struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type ManifestCard struct {
	Title     string            `json:"title"`
	Summary   string            `json:"summary"`
	Status    string            `json:"status"`
	SortOrder float64           `json:"sort_order"`
	Messages  []ManifestMessage `json:"messages"`
}

type ManifestMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
	// RunGroup labels the source task_run_id this message belonged to (per-card
	// "r1"/"r2"/…) so a fork can regroup history into fresh synthetic runs.
	RunGroup string `json:"run_group,omitempty"`
	Seq      *int   `json:"seq,omitempty"`
	// AgentHandle is the authoring agent's stable @handle, set ONLY on agent-role
	// messages. The source message's author_agent_id is not portable across a
	// fork (it points at a per-instance row), and plain agent messages
	// (assistant_text/tool_use/…) carry no author id in their content — so the
	// handle is the only way a fork can reconstruct authorship. ForkTemplate maps
	// it back to a NEW agent id for both the synthetic run's agent and the
	// cloned message's author. An agent that authored messages is always present
	// in TemplateManifest.Agents even if it was never @-mentioned.
	AgentHandle string `json:"agent_handle,omitempty"`
}

type ManifestAgent struct {
	Handle       string          `json:"handle"`
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	Instructions string          `json:"instructions"`
	Model        *string         `json:"model,omitempty"`
	Skills       json.RawMessage `json:"skills"`
	Commands     json.RawMessage `json:"commands"`
	Subagents    json.RawMessage `json:"subagents"`
	Hooks        json.RawMessage `json:"hooks"`
	CustomArgs   json.RawMessage `json:"custom_args"`

	// Secret-bearing fields, intentionally UNTAGGED so they never serialize.
	customEnv json.RawMessage
	mcpConfig json.RawMessage
}

// CanonicalManifestBytes produces deterministic bytes for hashing AND storage.
// Go's encoding/json sorts map keys and preserves struct field order, so for a
// fixed struct shape this is stable. The untagged secret fields are dropped.
// Mirrors plugin_pack.go: hash exactly these bytes, store exactly these bytes,
// never unmarshal+remarshal for the checksum.
func CanonicalManifestBytes(m *TemplateManifest) ([]byte, error) {
	return json.Marshal(m)
}

func ChecksumSHA256(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
