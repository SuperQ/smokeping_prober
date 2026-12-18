// Copyright 2018 Ben Kochie <superq@gmail.com>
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

package main

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	_ "net/http/pprof"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/alecthomas/kingpin/v2"
	probing "github.com/prometheus-community/pro-bing"
	"github.com/prometheus/client_golang/prometheus"
	versioncollector "github.com/prometheus/client_golang/prometheus/collectors/version"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/prometheus/common/promslog"
	"github.com/prometheus/common/promslog/flag"
	"github.com/prometheus/common/version"
	"github.com/prometheus/exporter-toolkit/web"
	"github.com/prometheus/exporter-toolkit/web/kingpinflag"
	"go.uber.org/automaxprocs/maxprocs"
	"golang.org/x/sync/errgroup"

	"github.com/SuperQ/smokeping_prober/config"
)

var (
	// Generated with: prometheus.ExponentialBuckets(0.00005, 2, 20)
	//defaultBuckets = "5e-05,0.0001,0.0002,0.0004,0.0008,0.0016,0.0032,0.0064,0.0128,0.0256,0.0512,0.1024,0.2048,0.4096,0.8192,1.6384,3.2768,6.5536,13.1072,26.2144"
	defaultBuckets = "0.01,0.02,0.03,0.04,0.05,0.075,0.1,0.15,0.2,0.25,0.3,0.4,0.5,0.75,1.0,1.5"
	defaultRatioBuckets = "0.5,0.7,0.8,0.9,0.95,0.97,0.98,0.99,1.0,1.01,1.02,1.03,1.05,1.1,1.2,1.3,1.5,2,3,5"

	logger *slog.Logger

	sc = &config.SafeConfig{
		C: &config.Config{},
	}

	proberErrors = promauto.NewCounter(
		prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "prober_errors_total",
			Help:      "The number of probers that returned an error.",
		},
	)
)

type hostList []string

func (h *hostList) Set(value string) error {
	if value == "" {
		return fmt.Errorf("'%s' is not valid hostname", value)
	}
	*h = append(*h, value)
	return nil
}

func (h *hostList) String() string {
	return ""
}

func (h *hostList) IsCumulative() bool {
	return true
}

func HostList(s kingpin.Settings) (target *[]string) {
	target = new([]string)
	s.SetValue((*hostList)(target))
	return target
}

type probe struct {
	pinger *probing.Pinger
	labels prometheus.Labels
	median medianTracker // nil until median.go exists: collector skips it
}

type smokePingers struct {
	started     []probe
	prepared    []probe
	g           *errgroup.Group
	maxInterval time.Duration
}

func (s *smokePingers) sizeOfPrepared() int {
	if s.prepared != nil {
		return len(s.prepared)
	}
	return 0
}

func (s *smokePingers) start() {
	if s.sizeOfPrepared() == 0 {
		return
	}
	if s.g != nil {
		err := s.stop()
		if err != nil {
			logger.Warn("At least one previous pinger failed to run", "err", err)
		}
	}
	s.g = new(errgroup.Group)
	s.started = s.prepared
	splay := time.Duration(s.maxInterval.Nanoseconds() / int64(len(s.started)))
	for _, pr := range s.started {
		pinger := pr.pinger
		logger.Info("Starting prober", "address", pinger.Addr(), "interval", pinger.Interval, "size_bytes", pinger.Size, "source_address", pinger.Source)
		s.g.Go(
			func() error {
				err := pinger.Run()
				if err != nil {
					proberErrors.Inc()
					logger.Warn("Pinger exited with error",
						"address", pinger.Addr(),
						"interval", pinger.Interval,
						"size_bytes", pinger.Size,
						"source_address", pinger.Source,
						"err", err,
					)
				}
				return err
			})
		time.Sleep(splay)
	}
	s.prepared = nil
}

func (s *smokePingers) stop() error {
	if s.g == nil {
		return nil
	}
	if s.started == nil {
		return nil
	}
	for _, pr := range s.started {
		pr.pinger.Stop()
	}
	if err := s.g.Wait(); err != nil {
		return fmt.Errorf("pingers failed: %v", err)
	}
	return nil
}




func (s *smokePingers) prepare(hosts *[]string, interval *time.Duration, privileged *bool, sizeBytes *int, tosField *uint8) error {
    sc.RLock()
    defer sc.RUnlock()

    probes := make([]probe, 0, len(sc.C.Probes))
    maxInterval := *interval
    for _, pc := range sc.C.Probes {
	pinger := probing.New(pc.Host)
	pinger.Interval = pc.Interval
	pinger.RecordRtts = false
	pinger.RecordTTLs = false
	pinger.SetNetwork(pc.Network)
	pinger.Size = pc.Size
	pinger.SetTrafficClass(pc.ToS)
	pinger.Source = pc.Source
	if pc.Protocol == "icmp" {
	    pinger.SetPrivileged(true)
	}
	if err := pinger.Resolve(); err != nil {
	    return fmt.Errorf("failed to resolve pinger for %s: %v", pc.Host, err)
	}
	logger.Info("Pinger resolved", "host", pc.Host, "ip_addr", pinger.IPAddr(),
	    "interval", pc.Interval, "labels", pc.Labels)

	if pc.Interval > maxInterval {
	    maxInterval = pc.Interval
	}
	probes = append(probes, probe{
	    pinger: pinger,
	    labels: pc.Labels,
	    median: newMedianEstimator(pc.Interval, pc.MedianHorizon, pc.MedianWarmup),
	})
    }
    s.prepared = probes
    s.maxInterval = maxInterval
    return nil
}

func buildLabelNamesFromConfig() []string {
    base := []string{"ip", "host", "source", "tos"}
    m := map[string]struct{}{}
    sc.RLock()
    defer sc.RUnlock()
    for _, p := range sc.C.Probes {
	for k := range p.Labels {
	    if k == "ip" || k == "host" || k == "source" || k == "tos" {
		continue
	    }
	    m[k] = struct{}{}
	}
    }
    extras := make([]string, 0, len(m))
    for k := range m {
	extras = append(extras, k)
    }
    slices.Sort(extras)
    return append(base, extras...)
}

func parseBuckets(buckets string) ([]float64, error) {
	bucketstrings := strings.Split(buckets, ",")
	bucketlist := make([]float64, len(bucketstrings))
	for i := range bucketstrings {
		value, err := strconv.ParseFloat(bucketstrings[i], 64)
		if err != nil {
			return nil, err
		}
		bucketlist[i] = value
	}
	return bucketlist, nil
}

func init() {
	prometheus.MustRegister(versioncollector.NewCollector("smokeping_prober"))
}

func main() {
	var (
		configFile   = kingpin.Flag("config.file", "Optional smokeping_prober configuration yaml file.").String()
		metricsPath  = kingpin.Flag("web.telemetry-path", "Path under which to expose metrics.").Default("/metrics").String()
		webConfig    = kingpinflag.AddFlags(kingpin.CommandLine, ":9374")

		buckets      = kingpin.Flag("buckets", "A comma delimited list of buckets to use").Default(defaultBuckets).String()
		ratioBuckets = kingpin.Flag("ratio-buckets", "A comma delimited list of buckets for the RTT/median ratio histogram").Default(defaultRatioBuckets).String()
		factor       = kingpin.Flag("native-histogram-factor", "The scaling factor for native histogram buckets").Hidden().Default("1.05").Float()
		interval     = kingpin.Flag("ping.interval", "Ping interval duration").Short('i').Default("1s").Duration()
		privileged   = kingpin.Flag("privileged", "Run in privileged ICMP mode").Default("true").Bool()
		sizeBytes    = kingpin.Flag("ping.size", "Ping packet size in bytes").Short('s').Default("56").Int()
		tosField     = kingpin.Flag("ping.tos", "Ping packet ToS field").Short('O').Default("0x00").Uint8()
		hosts        = HostList(kingpin.Arg("hosts", "List of hosts to ping"))
	)

	var smokePingers smokePingers
	var smokepingCollector *SmokepingCollector
	var pingResponseSeconds *prometheus.HistogramVec

	promslogConfig := &promslog.Config{}
	flag.AddFlags(kingpin.CommandLine, promslogConfig)
	kingpin.Version(version.Print("smokeping_prober"))
	kingpin.HelpFlag.Short('h')
	kingpin.Parse()
	logger = promslog.New(promslogConfig)

	logger.Info("Starting smokeping_prober", "version", version.Info())
	logger.Info("Build context", "build_context", version.BuildContext())

	if *sizeBytes < 24 || *sizeBytes > 65535 {
		logger.Error("Invalid packet size. (24-65535)", "bytes", *sizeBytes)
		os.Exit(1)
	}

	l := func(format string, a ...interface{}) {
		logger.Info(fmt.Sprintf(strings.TrimPrefix(format, "maxprocs: "), a...), "component", "automaxprocs")
	}
	if _, err := maxprocs.Set(maxprocs.Logger(l)); err != nil {
		logger.Warn("Failed to set GOMAXPROCS automatically", "component", "automaxprocs", "err", err)
	}

	if err := sc.ReloadConfig(*configFile); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			logger.Info("ignoring missing config file", "filename", *configFile)
		} else {
			logger.Error("error loading config", "filename", err.Error())
			os.Exit(1)
		}
	}

	bucketlist, err := parseBuckets(*buckets)
	if err != nil {
		logger.Error("Failed to parse buckets", "err", err)
		os.Exit(1)
	}

	ratioBucketlist, err := parseBuckets(*ratioBuckets)
	if err != nil {
		logger.Error("Failed to parse ratio buckets", "err", err)
		os.Exit(1)
	}

	labelNames := buildLabelNamesFromConfig()
	pingResponseSeconds = initMetrics(labelNames, bucketlist, ratioBucketlist,  *factor)
	prometheus.MustRegister(pingResponseSeconds)

	err = smokePingers.prepare(hosts, interval, privileged, sizeBytes, tosField)
	if err != nil {
		logger.Error("Unable to create ping", "err", err)
		os.Exit(1)
	}

	if smokePingers.sizeOfPrepared() == 0 {
		logger.Error("no targets specified on command line or in config file")
		os.Exit(1)
	}

	smokePingers.start()
	smokepingCollector = NewSmokepingCollector(smokePingers.started, labelNames, *pingResponseSeconds)
	prometheus.MustRegister(smokepingCollector)

	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	reloadCh := make(chan chan error)
	go func() {
		for {
			var errCallback func(e error)
			var successCallback func()
			select {
			case <-hup:
				errCallback = func(_ error) {}
				successCallback = func() {}
			case rc := <-reloadCh:
				errCallback = func(e error) {
					rc <- e
				}
				successCallback = func() {
					rc <- nil
				}
			}
			if err := sc.ReloadConfig(*configFile); err != nil {
				logger.Error("Error reloading config", "err", err)
				errCallback(err)
				continue
			}

			// Re-init metrics and collector with possibly updated label keys
			newLabelNames := buildLabelNamesFromConfig()
			prometheus.Unregister(pingResponseSeconds)
			pingResponseSeconds = initMetrics(newLabelNames, bucketlist, ratioBucketlist, *factor)
			prometheus.MustRegister(pingResponseSeconds)

			err = smokePingers.prepare(hosts, interval, privileged, sizeBytes, tosField)
			if err != nil {
				logger.Error("Unable to create ping from config", "err", err)
				errCallback(err)
				continue
			}
			if smokePingers.sizeOfPrepared() == 0 {
				logger.Error("No targets specified on command line or in config file")
				errCallback(fmt.Errorf("no targets specified"))
				continue
			}

			smokePingers.start()

			// Recreate collector to reflect any label set changes
			prometheus.Unregister(smokepingCollector)
			smokepingCollector = NewSmokepingCollector(smokePingers.started, newLabelNames, *pingResponseSeconds)
			prometheus.MustRegister(smokepingCollector)

			logger.Info("Reloaded config file")
			successCallback()
		}
	}()

	http.Handle(*metricsPath, promhttp.Handler())
	http.HandleFunc("/-/healthy", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("Healthy"))
	})
	http.HandleFunc("/-/reload",
		func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "POST" {
				w.WriteHeader(http.StatusMethodNotAllowed)
				fmt.Fprintf(w, "This endpoint requires a POST request.\n")
				return
			}

			rc := make(chan error)
			reloadCh <- rc
			if err := <-rc; err != nil {
				http.Error(w, fmt.Sprintf("Failed to reload config: %s", err), http.StatusInternalServerError)
			}
		})
	if *metricsPath != "/" && *metricsPath != "" {
		landingConfig := web.LandingConfig{
			Name:        "Smokeping Prober",
			Description: "Smokeping-style packet prober for Prometheus",
			Version:     version.Info(),
			Links: []web.LandingLinks{
				{
					Address: *metricsPath,
					Text:    "Metrics",
				},
			},
		}
		landingPage, err := web.NewLandingPage(landingConfig)
		if err != nil {
			logger.Error("Failed to created landing page", "err", err)
			os.Exit(1)
		}
		http.Handle("/", landingPage)
	}

	server := &http.Server{}
	if err := web.ListenAndServe(server, webConfig, logger); err != nil {
		logger.Error("Failed to run web server", "err", err)
		os.Exit(1)
	}

	err = smokePingers.stop()
	if err != nil {
		logger.Error("Failed to run smoke pingers", "err", err)
	}
}
