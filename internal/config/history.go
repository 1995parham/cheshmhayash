package config

import (
	"errors"
	"time"
)

// History configures the bounded, per-cluster, in-memory overview history
// (GET /api/jsm/clusters/{c}/history). It is extracted from the overview
// refreshes the cache performs anyway, so enabling it adds no NATS
// monitoring requests and no payload to the overview stream. Memory is
// bounded by the window and the series caps; there is no persistence.
type History struct {
	// Enabled turns the history on. When false no samples are recorded
	// and /history answers 503.
	Enabled bool `json:"enabled" koanf:"enabled"`
	// WindowSeconds is how far back the history reaches (default 900 =
	// the 15-minute window the UI charts).
	WindowSeconds int `json:"window_seconds" koanf:"window_seconds"`
	// MaxSamplesPerSeries hard-caps one series' points (fast refresh).
	MaxSamplesPerSeries int `json:"max_samples_per_series" koanf:"max_samples_per_series"`
	// MaxSeriesPerCluster caps tracked resources per cluster. A resource
	// that is gone makes room for a new one; while every tracked resource
	// is live, new ones are refused, so churn cannot grow the store.
	MaxSeriesPerCluster int `json:"max_series_per_cluster" koanf:"max_series_per_cluster"`
	// MaxSeriesTotal caps tracked resources across all clusters.
	MaxSeriesTotal int `json:"max_series_total" koanf:"max_series_total"`
}

// Window is WindowSeconds as a duration.
func (h History) Window() time.Duration {
	return time.Duration(h.WindowSeconds) * time.Second
}

func (h History) validate() error {
	if !h.Enabled {
		return nil
	}
	var errs []error
	if h.WindowSeconds <= 0 {
		errs = append(errs, errors.New("window_seconds must be positive"))
	}
	if h.MaxSamplesPerSeries <= 0 {
		errs = append(errs, errors.New("max_samples_per_series must be positive"))
	}
	if h.MaxSeriesPerCluster <= 0 {
		errs = append(errs, errors.New("max_series_per_cluster must be positive"))
	}
	if h.MaxSeriesTotal <= 0 {
		errs = append(errs, errors.New("max_series_total must be positive"))
	}
	return errors.Join(errs...)
}
