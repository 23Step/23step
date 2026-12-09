package watchtower

import (
	"embed"
	"fmt"
	"path"
)

//go:embed presets/policies/*.yaml presets/network/*/*.yaml
var presetsFS embed.FS

// PolicyPresetYAML returns the embedded OSS policy.yaml preset for level
// ("off", "relaxed", "balanced", "strict").
func PolicyPresetYAML(level string) (string, error) {
	norm := NormalizePreset(level)
	if norm == "" || norm == PresetCustom {
		return "", fmt.Errorf("unknown preset %q (valid: off, relaxed, balanced, strict)", level)
	}
	raw, err := presetsFS.ReadFile(path.Join("presets/policies", norm+".yaml"))
	if err != nil {
		return "", fmt.Errorf("read policy preset %q: %w", norm, err)
	}
	return string(raw), nil
}

// NetworkPresetFiles returns the embedded modular network config files
// (domains.yaml, mcp.yaml, dlp.yaml, taint.yaml) for the requested safety level.
func NetworkPresetFiles(level string) ([]NetworkFileDoc, error) {
	norm := NormalizePreset(level)
	if norm == "" || norm == PresetCustom {
		return nil, fmt.Errorf("unknown network preset %q (valid: off, relaxed, balanced, strict)", level)
	}
	out := make([]NetworkFileDoc, 0, len(StandardNetworkFiles))
	for _, name := range StandardNetworkFiles {
		raw, err := presetsFS.ReadFile(path.Join("presets/network", norm, name))
		if err != nil {
			return nil, fmt.Errorf("read network preset %q/%s: %w", norm, name, err)
		}
		out = append(out, NetworkFileDoc{
			Name:    name,
			Kind:    InferNetworkFileKind(name),
			Content: string(raw),
		})
	}
	return out, nil
}

// DefaultOffBundle returns the default Watchtower ConfigBundle (off mode).
func DefaultOffBundle(orgID string) ConfigBundle {
	pol, _ := PolicyPresetYAML(PresetOff)
	netFiles, _ := NetworkPresetFiles(PresetOff)
	b := ConfigBundle{
		OrgID:         orgID,
		Version:       1,
		PolicyPreset:  PresetOff,
		PolicyYAML:    pol,
		NetworkPreset: PresetOff,
		NetworkFiles:  netFiles,
		Presets:       ListPresetInfos(),
	}
	b.ETag = ComputeBundleETag(b.PolicyPreset, b.PolicyYAML, b.NetworkPreset, b.NetworkFiles)
	return b
}

// ListPresetInfos returns summary metadata for all built-in safety-level presets.
func ListPresetInfos() []PresetInfo {
	meta := []struct {
		id, label, desc, netMode string
	}{
		{
			id:      PresetOff,
			label:   "Off",
			desc:    "Passive inventory only — no inline ASK/DENY gates or proxy blocking.",
			netMode: "Disabled",
		},
		{
			id:      PresetRelaxed,
			label:   "Relaxed",
			desc:    "Light seatbelt: blocks catastrophic shell commands & leaked private keys; confirms force-push & destructive SQL.",
			netMode: "Audit + critical DLP & schema-pin alerts",
		},
		{
			id:      PresetBalanced,
			label:   "Balanced",
			desc:    "Recommended for teams: protects credentials, git history, hooks, SQL, MCP rug-pulls, secret egress, and lethal-trifecta flows.",
			netMode: "Schema pinning, secret DLP, risky domain & toxic-flow gates",
		},
		{
			id:      PresetStrict,
			label:   "Strict",
			desc:    "High-assurance mode: hard-denies credential reads, untrusted remote scripts, unpinned MCP servers, high-entropy leaks, and unlisted domains.",
			netMode: "Default-ASK domains, strict MCP allowlist, response redaction & hard taint deny",
		},
	}
	out := make([]PresetInfo, 0, len(meta))
	for _, m := range meta {
		info := PresetInfo{
			ID:          m.id,
			Label:       m.label,
			Description: m.desc,
			NetworkMode: m.netMode,
		}
		if raw, err := PolicyPresetYAML(m.id); err == nil {
			if p, err := ParsePolicy(raw); err == nil {
				for _, r := range p.Rules {
					if !r.Enabled {
						continue
					}
					info.PolicyRules++
					if r.Action == ActionAsk {
						info.AskRules++
					} else if r.Action == ActionDeny {
						info.DenyRules++
					}
				}
			}
		}
		out = append(out, info)
	}
	return out
}
