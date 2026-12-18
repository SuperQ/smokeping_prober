// Copyright 2021 Ben Kochie <superq@gmail.com>
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package config

import (
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	yaml "gopkg.in/yaml.v2"
)

const namespace = "smokeping_prober"

// minHorizonIntervals is the smallest allowed median_horizon expressed in
// ping intervals. Below it the multiplicative step of the median estimator
// gets coarse (10 intervals is already ~7% per sample).
const minHorizonIntervals = 10

var (
	configReloadSuccess = promauto.NewGauge(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "config_last_reload_successful",
		Help:      "smokeping_prober config loaded successfully.",
	})

	configReloadSeconds = promauto.NewGauge(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "config_last_reload_success_timestamp_seconds",
		Help:      "Timestamp of the last successful configuration reload.",
	})

	// DefaultProbe holds the values used when neither the target group
	// nor the host sets a parameter.
	DefaultProbe = Probe{
		Interval:      time.Second,
		Network:       "ip",
		Protocol:      "icmp",
		Size:          56,
		MedianHorizon: 5 * time.Minute,
		MedianWarmup:  30 * time.Second,
	}
)

// ProbeSettings holds every per-probe parameter that can be set on a
// target group and overridden on a single host. It is embedded in both
// TargetGroup and Host with ",inline", so in YAML the keys sit directly
// on the group or host, as before.
//
// Pointer fields: nil means "not set on this level, inherit from above".
// This keeps an explicit zero (for example "tos: 0") distinguishable
// from "not set".
type ProbeSettings struct {
	Interval      *time.Duration    `yaml:"interval,omitempty"`
	Network       *string           `yaml:"network,omitempty"`
	Protocol      *string           `yaml:"protocol,omitempty"`
	Size          *int              `yaml:"size,omitempty"`
	Source        *string           `yaml:"source,omitempty"`
	ToS           *uint8            `yaml:"tos,omitempty"`
	MedianHorizon *time.Duration    `yaml:"median_horizon,omitempty"`
	MedianWarmup  *time.Duration    `yaml:"median_warmup,omitempty"`
	Labels        map[string]string `yaml:"labels,omitempty"`
}

// applyTo overlays the parameters set in s onto p. Labels are merged
// key by key; a key set in s overwrites the same key already in p.
func (s *ProbeSettings) applyTo(p *Probe) {
	if s.Interval != nil {
		p.Interval = *s.Interval
	}
	if s.Network != nil {
		p.Network = *s.Network
	}
	if s.Protocol != nil {
		p.Protocol = *s.Protocol
	}
	if s.Size != nil {
		p.Size = *s.Size
	}
	if s.Source != nil {
		p.Source = *s.Source
	}
	if s.ToS != nil {
		p.ToS = *s.ToS
	}
	if s.MedianHorizon != nil {
		p.MedianHorizon = *s.MedianHorizon
	}
	if s.MedianWarmup != nil {
		p.MedianWarmup = *s.MedianWarmup
	}
	for k, v := range s.Labels {
		p.Labels[k] = v
	}
}

// Probe is the fully resolved configuration of one host: defaults, then
// the target group, then the host itself. Every field is set.
type Probe struct {
	Host          string
	Interval      time.Duration
	Network       string
	Protocol      string
	Size          int
	Source        string
	ToS           uint8
	MedianHorizon time.Duration
	MedianWarmup  time.Duration
	Labels        map[string]string
}

func (p *Probe) validate() error {
	if p.Host == "" {
		return fmt.Errorf("empty host")
	}
	if p.Interval <= 0 {
		return fmt.Errorf("interval must be > 0, got %s", p.Interval)
	}
	switch p.Network {
	case "ip", "ip4", "ip6":
	default:
		return fmt.Errorf("network must be one of ip, ip4, ip6, got %q", p.Network)
	}
	switch p.Protocol {
	case "icmp", "udp":
	default:
		return fmt.Errorf("protocol must be icmp or udp, got %q", p.Protocol)
	}
	if p.Size < 24 || p.Size > 65535 {
		return fmt.Errorf("packet size must be in the range 24-65535, got %d", p.Size)
	}
	if p.MedianHorizon < minHorizonIntervals*p.Interval {
		return fmt.Errorf("median_horizon %s is shorter than %d intervals (%s)",
			p.MedianHorizon, minHorizonIntervals, minHorizonIntervals*p.Interval)
	}
	if p.MedianWarmup < 0 {
		return fmt.Errorf("median_warmup must be >= 0, got %s", p.MedianWarmup)
	}
	return nil
}

// Host is one entry of a target group's hosts list.
type Host struct {
	Host          string `yaml:"host"`
	ProbeSettings `yaml:",inline"`
}

// TargetGroup is a named set of hosts sharing default settings.
type TargetGroup struct {
	Name          string `yaml:"name,omitempty"`
	ProbeSettings `yaml:",inline"`
	Hosts         []Host `yaml:"hosts"`
}

type Config struct {
	Targets []TargetGroup `yaml:"targets"`

	// Probes is the resolved list of all hosts, filled by ReloadConfig.
	// Not read from YAML.
	Probes []Probe `yaml:"-"`
}

// resolve builds the flat list of probes: for each host, start from
// DefaultProbe, overlay the group, then the host, then validate.
func (c *Config) resolve() ([]Probe, error) {
	var probes []Probe
	for _, tg := range c.Targets {
		for _, h := range tg.Hosts {
			p := DefaultProbe
			// Copying a struct copies a map field as a reference to the
			// same map. Give every probe its own map, otherwise all
			// probes would share (and overwrite) one set of labels.
			p.Labels = map[string]string{}

			tg.ProbeSettings.applyTo(&p)
			h.ProbeSettings.applyTo(&p)
			p.Host = h.Host

			if err := p.validate(); err != nil {
				return nil, fmt.Errorf("target group %q, host %q: %w", tg.Name, h.Host, err)
			}
			probes = append(probes, p)
		}
	}
	return probes, nil
}

type SafeConfig struct {
	sync.RWMutex
	C *Config
}

func (sc *SafeConfig) ReloadConfig(confFile string) (err error) {
	c := &Config{}
	defer func() {
		if err != nil {
			configReloadSuccess.Set(0)
		} else {
			configReloadSuccess.Set(1)
			configReloadSeconds.SetToCurrentTime()
		}
	}()

	yamlReader, err := os.Open(confFile)
	if err != nil {
		return fmt.Errorf("error reading config file: %w", err)
	}
	defer yamlReader.Close()
	decoder := yaml.NewDecoder(yamlReader)
	// Strict mode: unknown keys (typos like "median_horizn") are errors
	// instead of being silently ignored.
	decoder.SetStrict(true)

	if err = decoder.Decode(c); err != nil {
		return fmt.Errorf("error parsing config file: %w", err)
	}

	// Resolve and validate BEFORE swapping, so a bad file never
	// replaces a working config.
	if c.Probes, err = c.resolve(); err != nil {
		return fmt.Errorf("error in config file: %w", err)
	}

	sc.Lock()
	sc.C = c
	sc.Unlock()

	out, err := yaml.Marshal(c)
	if err != nil {
		return fmt.Errorf("error dumping config: %w", err)
	}

	fmt.Println(string(out))

	return nil
}
