package daemon

import (
	"context"
	"encoding/json"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// capability_probe.go builds the scheduling capabilities document the daemon
// reports at register and heartbeat time (W2). The document is stored
// server-side in agent_runtime.capabilities and consumed by the pool
// scheduler's matcher; its shape is:
//
//	{
//	  "tools":   {"git": "2.43.0", "docker": true, ...},
//	  "actions": ["code-edit", "test", ...]
//	}
//
// A tool maps to its detected version string, or to true when the binary is
// present but its version could not be read. Absent tools are omitted
// entirely so a selector requiring them simply never matches.
//
// This is data for the matcher — it is deliberately separate from the
// protocol capability negotiation (protocol.DaemonCapability*), per the
// design doc's D3 isolation rule.

// schedulingToolProbe describes one system tool whose presence and version
// are advertised in the capabilities document.
type schedulingToolProbe struct {
	// name is the key in the "tools" object.
	name string
	// command is the binary resolved on PATH.
	command string
	// versionArgs produce a version banner on stdout or stderr.
	versionArgs []string
}

// schedulingToolProbes is the fixed v1 toolset: the common toolchain a pool
// selector is expected to constrain on. Adding a tool is an entry here, not
// new code.
var schedulingToolProbes = []schedulingToolProbe{
	{name: "git", command: "git", versionArgs: []string{"--version"}},
	{name: "docker", command: "docker", versionArgs: []string{"--version"}},
	{name: "node", command: "node", versionArgs: []string{"--version"}},
	{name: "java", command: "java", versionArgs: []string{"-version"}},
	{name: "maven", command: "mvn", versionArgs: []string{"--version"}},
}

// toolProbeTimeout bounds a single `<tool> --version` invocation. Probing
// runs once at daemon startup; a wedged binary must not stall it.
const toolProbeTimeout = 3 * time.Second

// Vars so tests can stub probing without installing real toolchains.
var (
	toolLookPath = exec.LookPath
	// toolVersionOutput runs the tool's version command and returns its
	// combined stdout+stderr (java -version prints to stderr).
	toolVersionOutput = func(ctx context.Context, command string, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, command, args...)
		cmd.WaitDelay = time.Second
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
)

// toolVersionPattern extracts the first dotted version token from a version
// banner, tolerating a leading "v" (node) or surrounding quotes (java).
var toolVersionPattern = regexp.MustCompile(`v?(\d+(?:\.\d+)+)`)

// firstVersionToken returns the first version-looking token in a tool's
// version banner ("git version 2.43.0" -> "2.43.0"), or "" when none parses.
func firstVersionToken(banner string) string {
	m := toolVersionPattern.FindStringSubmatch(banner)
	if m == nil {
		return ""
	}
	return m[1]
}

// probeSchedulingTools returns the "tools" object of the capabilities
// document: present tools mapped to their version string (or true when the
// version is unreadable), absent tools omitted.
func probeSchedulingTools() map[string]any {
	tools := map[string]any{}
	for _, probe := range schedulingToolProbes {
		if _, err := toolLookPath(probe.command); err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), toolProbeTimeout)
		banner, err := toolVersionOutput(ctx, probe.command, probe.versionArgs...)
		cancel()
		if err == nil {
			if version := firstVersionToken(banner); version != "" {
				tools[probe.name] = version
				continue
			}
		}
		tools[probe.name] = true
	}
	return tools
}

// RuntimeCapabilitiesDocument is the JSON document stored in
// agent_runtime.capabilities for this daemon's runtimes.
type RuntimeCapabilitiesDocument struct {
	// Tools maps a tool name to its version string, or true when present
	// with an unreadable version.
	Tools map[string]any `json:"tools"`
	// Actions lists the capability verbs this daemon claims (e.g.
	// "code-edit", "test"); matched against a selector's requires.actions.
	Actions []string `json:"actions"`
}

// BuildRuntimeCapabilities assembles the capabilities document from the
// daemon config: probed system tools plus the configured (or default)
// action set.
func BuildRuntimeCapabilities(cfg Config) RuntimeCapabilitiesDocument {
	actions := cfg.CapabilityActions
	if len(actions) == 0 {
		actions = append([]string(nil), DefaultCapabilityActions...)
	}
	return RuntimeCapabilitiesDocument{
		Tools:   probeSchedulingTools(),
		Actions: actions,
	}
}

// RuntimePoolInfo is the pool/labels/capabilities triple the daemon reports
// to the server at register and heartbeat time (W2). Every field is optional
// on the wire: old servers ignore the unknown JSON keys, and the server only
// treats the triple as advertised when Pool is non-empty.
type RuntimePoolInfo struct {
	Pool         string            `json:"pool,omitempty"`
	Labels       map[string]string `json:"labels,omitempty"`
	Capabilities json.RawMessage   `json:"capabilities,omitempty"`
}

// NewRuntimePoolInfo builds the reported triple from the daemon config. The
// capabilities document is marshaled once at startup — re-probing tools on
// every 15s heartbeat would spawn processes per beat for no observable gain.
func NewRuntimePoolInfo(cfg Config) *RuntimePoolInfo {
	pool := strings.TrimSpace(cfg.Pool)
	if pool == "" {
		pool = DefaultPool
	}
	// Marshaling this fixed shape cannot fail; fall back to an empty
	// document rather than dropping the whole triple if it ever does.
	capabilities, err := json.Marshal(BuildRuntimeCapabilities(cfg))
	if err != nil {
		capabilities = []byte("{}")
	}
	var labels map[string]string
	if len(cfg.Labels) > 0 {
		labels = make(map[string]string, len(cfg.Labels))
		for k, v := range cfg.Labels {
			labels[k] = v
		}
	}
	return &RuntimePoolInfo{
		Pool:         pool,
		Labels:       labels,
		Capabilities: capabilities,
	}
}
