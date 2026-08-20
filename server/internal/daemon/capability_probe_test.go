package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestFirstVersionToken(t *testing.T) {
	cases := []struct {
		banner string
		want   string
	}{
		{"git version 2.43.0", "2.43.0"},
		{"Docker version 24.0.7, build afdd53b", "24.0.7"},
		{"v22.1.0", "22.1.0"},
		{`openjdk version "17.0.9" 2023-10-17`, "17.0.9"},
		{"Apache Maven 3.9.6 (bc0240f3c744dd6b6ec2920b3cd08dcc295161ae)", "3.9.6"},
		{"no version here", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := firstVersionToken(tc.banner); got != tc.want {
			t.Errorf("firstVersionToken(%q) = %q, want %q", tc.banner, got, tc.want)
		}
	}
}

// stubToolProbe replaces the probe hooks with a scripted toolset: present
// maps command name -> version banner ("" = present but version unreadable,
// simulated by a probe error).
func stubToolProbe(t *testing.T, present map[string]string, failing map[string]bool) {
	t.Helper()
	origLookPath, origVersion := toolLookPath, toolVersionOutput
	t.Cleanup(func() { toolLookPath, toolVersionOutput = origLookPath, origVersion })
	toolLookPath = func(name string) (string, error) {
		if _, ok := present[name]; ok {
			return "/usr/bin/" + name, nil
		}
		return "", errors.New("not found")
	}
	toolVersionOutput = func(_ context.Context, command string, _ ...string) (string, error) {
		if failing[command] {
			return "", errors.New("exit status 1")
		}
		return present[command], nil
	}
}

func TestProbeSchedulingTools(t *testing.T) {
	stubToolProbe(t, map[string]string{
		"git":    "git version 2.43.0",
		"docker": "Docker version 24.0.7, build afdd53b",
	}, map[string]bool{"docker": false})

	tools := probeSchedulingTools()
	if tools["git"] != "2.43.0" {
		t.Fatalf("tools[git] = %v, want 2.43.0", tools["git"])
	}
	if tools["docker"] != "24.0.7" {
		t.Fatalf("tools[docker] = %v, want 24.0.7", tools["docker"])
	}
	// Absent tools are omitted so a selector requiring them cannot match.
	for _, absent := range []string{"node", "java", "maven"} {
		if _, ok := tools[absent]; ok {
			t.Fatalf("tools[%s] present, want omitted", absent)
		}
	}
}

func TestProbeSchedulingTools_UnreadableVersionFallsBackToTrue(t *testing.T) {
	stubToolProbe(t, map[string]string{"git": ""}, map[string]bool{"git": true})
	tools := probeSchedulingTools()
	if tools["git"] != true {
		t.Fatalf("tools[git] = %v, want true for present-but-unreadable", tools["git"])
	}
}

func TestBuildRuntimeCapabilities(t *testing.T) {
	stubToolProbe(t, map[string]string{"git": "git version 2.43.0"}, nil)

	doc := BuildRuntimeCapabilities(Config{})
	if !reflect.DeepEqual(doc.Actions, DefaultCapabilityActions) {
		t.Fatalf("actions = %v, want default %v", doc.Actions, DefaultCapabilityActions)
	}
	if doc.Tools["git"] != "2.43.0" {
		t.Fatalf("tools = %v", doc.Tools)
	}

	doc = BuildRuntimeCapabilities(Config{CapabilityActions: []string{"code-edit", "pr-create"}})
	if !reflect.DeepEqual(doc.Actions, []string{"code-edit", "pr-create"}) {
		t.Fatalf("actions = %v, want configured set", doc.Actions)
	}
}

func TestNewRuntimePoolInfo(t *testing.T) {
	stubToolProbe(t, map[string]string{"git": "git version 2.43.0"}, nil)

	info := NewRuntimePoolInfo(Config{})
	if info.Pool != DefaultPool {
		t.Fatalf("pool = %q, want %q", info.Pool, DefaultPool)
	}
	if info.Labels != nil {
		t.Fatalf("labels = %v, want nil for unconfigured daemon", info.Labels)
	}
	var doc RuntimeCapabilitiesDocument
	if err := json.Unmarshal(info.Capabilities, &doc); err != nil {
		t.Fatalf("capabilities unmarshal: %v", err)
	}
	if doc.Tools["git"] != "2.43.0" || !reflect.DeepEqual(doc.Actions, DefaultCapabilityActions) {
		t.Fatalf("capabilities doc = %+v", doc)
	}

	info = NewRuntimePoolInfo(Config{
		Pool:              " gpu ",
		Labels:            map[string]string{"region": "us"},
		CapabilityActions: []string{"test"},
	})
	if info.Pool != "gpu" {
		t.Fatalf("pool = %q, want gpu (trimmed)", info.Pool)
	}
	if !reflect.DeepEqual(info.Labels, map[string]string{"region": "us"}) {
		t.Fatalf("labels = %v", info.Labels)
	}
}

func TestDaemonClientCapabilities_IncludesPoolSchedV1(t *testing.T) {
	caps := strings.Split(daemonClientCapabilities(), ",")
	found := false
	for _, c := range caps {
		if c == protocol.DaemonCapabilityPoolSchedV1 {
			found = true
		}
	}
	if !found {
		t.Fatalf("daemonClientCapabilities = %q, missing %q", caps, protocol.DaemonCapabilityPoolSchedV1)
	}
}

func TestLoadConfig_PoolLabelsCapabilityActions(t *testing.T) {
	stageFakeAgent(t)
	// Isolate from any operator-exported env on the dev machine.
	t.Setenv("MULTICA_DAEMON_POOL", "")
	t.Setenv("MULTICA_DAEMON_LABELS", "")
	t.Setenv("MULTICA_DAEMON_CAPABILITY_ACTIONS", "")

	load := func(ov Overrides) Config {
		t.Helper()
		ov.ServerURL = "http://localhost:8080"
		ov.WorkspacesRoot = t.TempDir()
		cfg, err := LoadConfig(ov)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		return cfg
	}

	// Defaults.
	cfg := load(Overrides{})
	if cfg.Pool != DefaultPool {
		t.Fatalf("Pool = %q, want %q", cfg.Pool, DefaultPool)
	}
	if cfg.Labels != nil {
		t.Fatalf("Labels = %v, want nil", cfg.Labels)
	}
	if !reflect.DeepEqual(cfg.CapabilityActions, DefaultCapabilityActions) {
		t.Fatalf("CapabilityActions = %v, want %v", cfg.CapabilityActions, DefaultCapabilityActions)
	}

	// Env channel, including malformed label pairs being dropped.
	t.Setenv("MULTICA_DAEMON_POOL", "gpu")
	t.Setenv("MULTICA_DAEMON_LABELS", "gpu=true, region = us ,bogus,=noval")
	t.Setenv("MULTICA_DAEMON_CAPABILITY_ACTIONS", "code-edit, test, pr-create")
	cfg = load(Overrides{})
	if cfg.Pool != "gpu" {
		t.Fatalf("Pool = %q, want gpu from env", cfg.Pool)
	}
	wantLabels := map[string]string{"gpu": "true", "region": "us"}
	if !reflect.DeepEqual(cfg.Labels, wantLabels) {
		t.Fatalf("Labels = %v, want %v", cfg.Labels, wantLabels)
	}
	if !reflect.DeepEqual(cfg.CapabilityActions, []string{"code-edit", "test", "pr-create"}) {
		t.Fatalf("CapabilityActions = %v", cfg.CapabilityActions)
	}

	// Flag/override channel wins over env.
	cfg = load(Overrides{Pool: "cpu", Labels: "arch=arm64", CapabilityActions: "test"})
	if cfg.Pool != "cpu" {
		t.Fatalf("Pool = %q, want cpu from override", cfg.Pool)
	}
	if !reflect.DeepEqual(cfg.Labels, map[string]string{"arch": "arm64"}) {
		t.Fatalf("Labels = %v, want arch=arm64 from override", cfg.Labels)
	}
	if !reflect.DeepEqual(cfg.CapabilityActions, []string{"test"}) {
		t.Fatalf("CapabilityActions = %v, want [test] from override", cfg.CapabilityActions)
	}
}
