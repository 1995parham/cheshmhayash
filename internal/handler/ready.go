package handler

import (
	"net/http"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/1995parham/cheshmhayash/internal/natsx"
)

// readyBody is the /readyz answer: one entry per configured cluster.
type readyBody struct {
	Ready    bool           `json:"ready"`
	Clusters []readyCluster `json:"clusters"`
}

type readyCluster struct {
	Name string `json:"name"`
	// Connected is true while the NATS connection is up.
	Connected bool `json:"connected"`
	// Status is nats.go's connection state (CONNECTED, RECONNECTING, …).
	Status string `json:"status"`
	// OverviewAgeSeconds is the time since the last overview refresh. It
	// is absent when the cache is off (no api component) or has not
	// refreshed yet.
	OverviewAgeSeconds *float64 `json:"overview_age_seconds,omitempty"`
	// OverviewError is the error of the last refresh, if it failed.
	OverviewError string `json:"overview_error,omitempty"`
}

// readyz reports, per cluster, whether its NATS connection is up and how
// old its cached overview is. It answers 503 only when no cluster is
// connected: one cluster down still leaves the dashboard useful for the
// others, and a pod that leaves the Service for that would hide the
// clusters that work. /healthz stays the liveness probe and never looks
// at NATS.
func readyz(mgr *natsx.Manager, cache *natsx.OverviewCache) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		body := readyBody{Clusters: []readyCluster{}}
		now := time.Now()
		if mgr != nil {
			for _, name := range mgr.Names() {
				c := mgr.Get(name)
				status := c.Conn().Status()
				rc := readyCluster{
					Name:      name,
					Connected: status == nats.CONNECTED,
					Status:    status.String(),
				}
				if cache != nil {
					if snap, ok := cache.Get(name); ok {
						age := now.Sub(snap.Updated).Seconds()
						rc.OverviewAgeSeconds = &age
						rc.OverviewError = snap.Err
					}
				}
				body.Ready = body.Ready || rc.Connected
				body.Clusters = append(body.Clusters, rc)
			}
		}
		status := http.StatusOK
		if !body.Ready {
			status = http.StatusServiceUnavailable
		}
		writeJSON(w, status, body)
	}
}
