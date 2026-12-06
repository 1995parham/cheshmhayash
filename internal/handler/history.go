package handler

import (
	"net/http"
	"time"
)

// historyReady gates the /history routes on the store being wired in.
// When the feature is off the routes stay registered (so the SPA gets a
// JSON answer instead of the index.html fallback) and answer 503.
func (j *jsm) historyReady(w http.ResponseWriter) bool {
	if j.hist == nil {
		writeJSON(w, http.StatusServiceUnavailable, apiError{
			Message: "overview history is disabled on this server (set history.enabled = true)",
		})
		return false
	}
	return true
}

// historyCluster resolves the cluster and ensures the store can serve
// it. Unknown clusters answer 404 like the rest of /api/jsm.
func (j *jsm) historyCluster(w http.ResponseWriter, r *http.Request) string {
	name := r.PathValue("cluster")
	if j.mgr.Get(name) == nil {
		writeJSON(w, http.StatusNotFound, apiError{Message: "cluster '" + name + "' not configured"})
		return ""
	}
	return name
}

// historyReport serves the bounded overview history summary: coverage,
// folded cluster totals and the top consumers by backlog growth. It
// reads memory only — no NATS requests.
func (j *jsm) historyReport(w http.ResponseWriter, r *http.Request) {
	if !j.historyReady(w) {
		return
	}
	name := j.historyCluster(w, r)
	if name == "" {
		return
	}
	rep, _ := j.hist.Report(name, time.Now())
	writeJSON(w, http.StatusOK, rep)
}

// historyServers serves per-server JS API activity series (derived from
// the same overview snapshots) plus the documented statement about
// NATS-traffic rates and connection counts.
func (j *jsm) historyServers(w http.ResponseWriter, r *http.Request) {
	if !j.historyReady(w) {
		return
	}
	name := j.historyCluster(w, r)
	if name == "" {
		return
	}
	rep, _ := j.hist.AllServers(name, time.Now())
	writeJSON(w, http.StatusOK, rep)
}

// historyStream serves one stream's storage trend.
func (j *jsm) historyStream(w http.ResponseWriter, r *http.Request) {
	if !j.historyReady(w) {
		return
	}
	name := j.historyCluster(w, r)
	if name == "" {
		return
	}
	account := r.URL.Query().Get("account")
	stream := r.PathValue("stream")
	if account == "" {
		writeJSON(w, http.StatusBadRequest, apiError{Message: "the account query parameter is required"})
		return
	}
	out, ok := j.hist.StreamSeries(name, account, stream, time.Now())
	if !ok {
		writeJSON(w, http.StatusNotFound, apiError{
			Message: "no history for stream '" + account + "/" + stream + "' in this window (it is deleted, unknown, or not yet sampled)",
		})
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// historyConsumer serves one consumer's pending vs ack-pending trend and
// its backlog growth.
func (j *jsm) historyConsumer(w http.ResponseWriter, r *http.Request) {
	if !j.historyReady(w) {
		return
	}
	name := j.historyCluster(w, r)
	if name == "" {
		return
	}
	account := r.URL.Query().Get("account")
	stream := r.URL.Query().Get("stream")
	consumer := r.PathValue("consumer")
	if account == "" || stream == "" {
		writeJSON(w, http.StatusBadRequest, apiError{Message: "the account and stream query parameters are required"})
		return
	}
	out, ok := j.hist.ConsumerSeries(name, account, stream, consumer, time.Now())
	if !ok {
		writeJSON(w, http.StatusNotFound, apiError{
			Message: "no history for consumer '" + account + "/" + stream + "/" + consumer + "' in this window (it is deleted, unknown, or not yet sampled)",
		})
		return
	}
	writeJSON(w, http.StatusOK, out)
}
