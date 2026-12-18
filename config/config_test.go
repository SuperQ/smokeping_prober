package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// load writes yamlText to a temp file and runs ReloadConfig on it.
func load(t *testing.T, sc *SafeConfig, yamlText string) error {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yml")
	if err := os.WriteFile(path, []byte(yamlText), 0o644); err != nil {
		t.Fatal(err)
	}
	return sc.ReloadConfig(path)
}

// mustLoad loads a config that is expected to be valid and returns its
// resolved probes indexed by host.
func mustLoad(t *testing.T, yamlText string) map[string]Probe {
	t.Helper()
	sc := &SafeConfig{}
	if err := load(t, sc, yamlText); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	byHost := map[string]Probe{}
	for _, p := range sc.C.Probes {
		byHost[p.Host] = p
	}
	return byHost
}

func TestDefaults(t *testing.T) {
	probes := mustLoad(t, `
targets:
  - name: g
    hosts:
      - host: 192.0.2.1
`)
	p := probes["192.0.2.1"]
	d := DefaultProbe
	if p.Interval != d.Interval || p.Network != d.Network || p.Protocol != d.Protocol ||
		p.Size != d.Size || p.ToS != 0 || p.MedianHorizon != d.MedianHorizon ||
		p.MedianWarmup != d.MedianWarmup {
		t.Fatalf("defaults not applied: %+v", p)
	}
	if p.Labels == nil || len(p.Labels) != 0 {
		t.Fatalf("labels: got %v, want empty non-nil map", p.Labels)
	}
}

func TestInheritanceAndOverride(t *testing.T) {
	probes := mustLoad(t, `
targets:
  - name: g
    interval: 2s
    tos: 0x10
    median_horizon: 10m
    hosts:
      - host: 192.0.2.1
      - host: 192.0.2.2
        interval: 500ms
        tos: 0
        median_warmup: 0s
`)
	a := probes["192.0.2.1"]
	if a.Interval != 2*time.Second || a.ToS != 0x10 || a.MedianHorizon != 10*time.Minute ||
		a.MedianWarmup != DefaultProbe.MedianWarmup {
		t.Errorf("host A should inherit from group: %+v", a)
	}
	b := probes["192.0.2.2"]
	if b.Interval != 500*time.Millisecond {
		t.Errorf("host B interval: got %s, want 500ms", b.Interval)
	}
	// Explicit zero on the host must override a non-zero group value.
	if b.ToS != 0 {
		t.Errorf("host B tos: got %#x, want explicit 0", b.ToS)
	}
	if b.MedianWarmup != 0 {
		t.Errorf("host B median_warmup: got %s, want explicit 0", b.MedianWarmup)
	}
	if b.MedianHorizon != 10*time.Minute {
		t.Errorf("host B median_horizon: got %s, want inherited 10m", b.MedianHorizon)
	}
}

func TestLabelsMergeOverwrite(t *testing.T) {
	probes := mustLoad(t, `
targets:
  - name: uplinks
    labels:
      region: Europe
      src: Bucharest
      isp: ''
    hosts:
      - host: 192.0.2.1
        labels:
          isp: Wnet
          city: Warsaw
      - host: 192.0.2.2
`)
	a := probes["192.0.2.1"].Labels
	want := map[string]string{"region": "Europe", "src": "Bucharest", "isp": "Wnet", "city": "Warsaw"}
	if len(a) != len(want) {
		t.Fatalf("host A labels: got %v, want %v", a, want)
	}
	for k, v := range want {
		if a[k] != v {
			t.Errorf("host A label %s: got %q, want %q", k, a[k], v)
		}
	}
	// Host B must not see host A's labels: every probe owns its map.
	b := probes["192.0.2.2"].Labels
	if b["isp"] != "" || b["city"] != "" || len(b) != 3 {
		t.Errorf("host B labels leaked from host A: %v", b)
	}
}

func TestValidationErrors(t *testing.T) {
	cases := []struct {
		name, yaml, wantErr string
	}{
		{"horizon too short", `
targets:
  - hosts:
      - host: 192.0.2.1
        median_horizon: 5s
`, "median_horizon"},
		{"size out of range", `
targets:
  - size: 10
    hosts:
      - host: 192.0.2.1
`, "packet size"},
		{"empty host", `
targets:
  - hosts:
      - labels: {a: b}
`, "empty host"},
		{"bad protocol", `
targets:
  - protocol: tcp
    hosts:
      - host: 192.0.2.1
`, "protocol"},
		{"negative warmup", `
targets:
  - hosts:
      - host: 192.0.2.1
        median_warmup: -1s
`, "median_warmup"},
		{"typo is rejected (strict)", `
targets:
  - hosts:
      - host: 192.0.2.1
        median_horizn: 5m
`, "median_horizn"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := load(t, &SafeConfig{}, c.yaml)
			if err == nil {
				t.Fatal("expected an error, got nil")
			}
			if !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("error %q does not mention %q", err, c.wantErr)
			}
		})
	}
}

func TestBadReloadKeepsOldConfig(t *testing.T) {
	sc := &SafeConfig{}
	if err := load(t, sc, "targets:\n  - hosts:\n      - host: 192.0.2.1\n"); err != nil {
		t.Fatal(err)
	}
	old := sc.C
	if err := load(t, sc, "targets:\n  - size: 1\n    hosts:\n      - host: 192.0.2.9\n"); err == nil {
		t.Fatal("expected an error for invalid config")
	}
	if sc.C != old {
		t.Fatal("invalid config replaced the working one")
	}
}
