package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/1995parham/cheshmhayash/internal/history"
	"github.com/1995parham/cheshmhayash/internal/metrics"
	"github.com/1995parham/cheshmhayash/internal/natsx"
	"github.com/1995parham/cheshmhayash/internal/ops/protect"
)

// maxStreamConfigBytes caps the body of a stream update. A StreamConfig
// is a few kilobytes even with many subjects and sources.
const maxStreamConfigBytes = 1 << 20

type jsm struct {
	mgr     *natsx.Manager
	cache   *natsx.OverviewCache // optional; when nil, /overview hits NATS directly
	hist    *history.Store       // optional; when nil, /history answers 503
	metrics *metrics.Metrics     // optional; nil records nothing
	log     *slog.Logger
}

func (j *jsm) register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/jsm/clusters/{cluster}/overview", j.overview)
	mux.HandleFunc("GET /api/jsm/clusters/{cluster}/overview/stream", j.overviewStream)
	mux.HandleFunc("GET /api/jsm/clusters/{cluster}/health", j.health)
	mux.HandleFunc("GET /api/jsm/clusters/{cluster}/history", j.historyReport)
	mux.HandleFunc("GET /api/jsm/clusters/{cluster}/history/servers", j.historyServers)
	mux.HandleFunc("GET /api/jsm/clusters/{cluster}/history/streams/{stream}", j.historyStream)
	mux.HandleFunc("GET /api/jsm/clusters/{cluster}/history/consumers/{consumer}", j.historyConsumer)
	mux.HandleFunc("GET /api/jsm/clusters/{cluster}/streams", j.listStreams)
	mux.HandleFunc("GET /api/jsm/clusters/{cluster}/streams/{stream}", j.streamInfo)
	mux.HandleFunc("PUT /api/jsm/clusters/{cluster}/streams/{stream}", j.updateStream)
	mux.HandleFunc("DELETE /api/jsm/clusters/{cluster}/streams/{stream}", j.deleteStream)
	mux.HandleFunc("POST /api/jsm/clusters/{cluster}/streams/{stream}/purge", j.purgeStream)
	mux.HandleFunc("GET /api/jsm/clusters/{cluster}/streams/{stream}/consumers", j.listConsumers)
	mux.HandleFunc("GET /api/jsm/clusters/{cluster}/streams/{stream}/consumers/{consumer}", j.consumerInfo)
	mux.HandleFunc("DELETE /api/jsm/clusters/{cluster}/streams/{stream}/consumers/{consumer}", j.deleteConsumer)
	mux.HandleFunc("POST /api/jsm/clusters/{cluster}/actions/meta-stepdown", j.metaStepdown)
	mux.HandleFunc("POST /api/jsm/clusters/{cluster}/streams/{stream}/actions/stepdown", j.streamStepdown)
	mux.HandleFunc("POST /api/jsm/clusters/{cluster}/streams/{stream}/consumers/{consumer}/actions/stepdown", j.consumerStepdown)
}

func (j *jsm) resolve(w http.ResponseWriter, r *http.Request) *natsx.Cluster {
	name := r.PathValue("cluster")
	c := j.mgr.Get(name)
	if c == nil {
		writeJSON(w, http.StatusNotFound, apiError{Message: "cluster '" + name + "' not configured"})
		return nil
	}
	return c
}

func parseOffset(r *http.Request) uint64 {
	v := r.URL.Query().Get("offset")
	if v == "" {
		return 0
	}
	n, err := strconv.ParseUint(v, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func requireConfirm(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Query().Get("confirm") != "true" {
		writeJSON(w, http.StatusPreconditionRequired, apiError{
			Message: "destructive action requires ?confirm=true",
		})
		return false
	}
	return true
}

// overview serves the latest JSZ overview. By default reads from the
// background cache (refreshed every natsx.DefaultOverviewPeriod). Pass
// ?live=true to force a NATS round-trip — useful when the operator wants
// truth at "now" and is OK paying the cost.
func (j *jsm) overview(w http.ResponseWriter, r *http.Request) {
	c := j.resolve(w, r)
	if c == nil {
		return
	}
	data, updated, ok := j.cachedOverview(w, c.Name(), r.URL.Query().Get("live") == "true")
	if !ok {
		return
	}
	if data != nil {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Overview-Age-Seconds", fmt.Sprintf("%.1f", time.Since(updated).Seconds()))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
		return
	}
	out, err := c.JSMOverview(r.Context())
	if err != nil {
		upstreamError(w, j.log, err)
		return
	}
	writeRawArray(w, out)
}

// cachedOverview returns the cached overview of the cluster and its time.
// It returns nil data when the caller must fetch a live one: live is set,
// the cache is off, or no refresh has completed yet. It returns ok=false
// after it wrote an error response for a failed refresh.
func (j *jsm) cachedOverview(w http.ResponseWriter, cluster string, live bool) (json.RawMessage, time.Time, bool) {
	if j.cache == nil || live {
		return nil, time.Time{}, true
	}
	snap, ok := j.cache.Get(cluster)
	if !ok {
		return nil, time.Time{}, true
	}
	if snap.Err != "" {
		writeJSON(w, http.StatusBadGateway, apiError{Message: snap.Err})
		return nil, time.Time{}, false
	}
	return snap.Data, snap.Updated, true
}

// marshalReplies joins NATS replies into one JSON array.
func marshalReplies(items []json.RawMessage) json.RawMessage {
	if items == nil {
		items = []json.RawMessage{}
	}
	b, err := json.Marshal(items)
	if err != nil {
		return json.RawMessage("[]")
	}
	return b
}

// overviewStream is an SSE endpoint that pushes a fresh overview on
// every cache refresh tick. Each message body is the same JSON array
// /overview returns; on refresh error a single `event: error` is sent.
// EventSource on the client side reconnects automatically.
func (j *jsm) overviewStream(w http.ResponseWriter, r *http.Request) {
	c := j.resolve(w, r)
	if c == nil {
		return
	}
	if j.cache == nil {
		http.Error(w, "overview cache disabled", http.StatusServiceUnavailable)
		return
	}
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no") // nginx
	w.WriteHeader(http.StatusOK)
	// A writer that cannot flush cannot stream; end the response.
	if err := rc.Flush(); err != nil {
		return
	}

	ch := j.cache.Subscribe(c.Name())
	defer j.cache.Unsubscribe(c.Name(), ch)
	defer j.metrics.StreamOpened()()

	ctx := r.Context()
	// Heartbeat so proxies don't drop an idle connection between refreshes.
	hb := time.NewTicker(20 * time.Second)
	defer hb.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-hb.C:
			if _, err := w.Write([]byte(": heartbeat\n\n")); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
		case snap, ok := <-ch:
			if !ok {
				return
			}
			if snap.Err != "" {
				msg, err := json.Marshal(snap.Err)
				if err != nil {
					return
				}
				if _, err := fmt.Fprintf(w, "event: error\ndata: %s\n\n", msg); err != nil {
					return
				}
			} else {
				// SSE data lines must not contain raw newlines. The
				// overview is a compact JSON array (one line), so a
				// single `data:` line is correct.
				if _, err := fmt.Fprintf(w, "data: %s\n\n", snap.Data); err != nil {
					return
				}
			}
			if err := rc.Flush(); err != nil {
				return
			}
		}
	}
}

func (j *jsm) listStreams(w http.ResponseWriter, r *http.Request) {
	c := j.resolve(w, r)
	if c == nil {
		return
	}
	out, err := c.ListStreams(r.Context(), parseOffset(r))
	if err != nil {
		upstreamError(w, j.log, err)
		return
	}
	writeRaw(w, out)
}

func (j *jsm) streamInfo(w http.ResponseWriter, r *http.Request) {
	c := j.resolve(w, r)
	if c == nil {
		return
	}
	out, err := c.StreamInfo(r.Context(), r.PathValue("stream"))
	if err != nil {
		upstreamError(w, j.log, err)
		return
	}
	writeRaw(w, out)
}

func (j *jsm) updateStream(w http.ResponseWriter, r *http.Request) {
	c := j.resolve(w, r)
	if c == nil {
		return
	}
	stream := r.PathValue("stream")

	var body map[string]json.RawMessage
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxStreamConfigBytes)).Decode(&body); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			writeJSON(w, http.StatusRequestEntityTooLarge, apiError{
				Message: fmt.Sprintf("stream config is larger than %d bytes", maxStreamConfigBytes),
			})
			return
		}
		writeJSON(w, http.StatusBadRequest, apiError{
			Message: "body must be a StreamConfig JSON object: " + err.Error(),
		})
		return
	}
	if body == nil { // the JSON value null
		writeJSON(w, http.StatusBadRequest, apiError{Message: "body must be a StreamConfig JSON object"})
		return
	}
	// Guard against silently renaming or targeting the wrong stream.
	if rawName, ok := body["name"]; ok {
		var n string
		if err := json.Unmarshal(rawName, &n); err != nil {
			writeJSON(w, http.StatusBadRequest, apiError{Message: "config.name must be a string"})
			return
		}
		if n != stream {
			writeJSON(w, http.StatusBadRequest, apiError{
				Message: "config name '" + n + "' does not match URL stream '" + stream + "'",
			})
			return
		}
	} else {
		// stream is a plain identifier; a quoted string is valid JSON, so we
		// skip json.Marshal (which can't fail here anyway).
		body["name"] = json.RawMessage(strconv.Quote(stream))
	}

	payload, err := json.Marshal(body)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiError{Message: "re-encode config: " + err.Error()})
		return
	}
	out, err := c.UpdateStream(r.Context(), stream, payload)
	if err != nil {
		upstreamError(w, j.log, err)
		return
	}
	writeRaw(w, out)
}

func (j *jsm) purgeStream(w http.ResponseWriter, r *http.Request) {
	if !requireConfirm(w, r) {
		return
	}
	c := j.resolve(w, r)
	if c == nil {
		return
	}
	out, err := c.PurgeStream(r.Context(), r.PathValue("stream"))
	if err != nil {
		upstreamError(w, j.log, err)
		return
	}
	writeRaw(w, out)
}

func (j *jsm) deleteStream(w http.ResponseWriter, r *http.Request) {
	if !requireConfirm(w, r) {
		return
	}
	c := j.resolve(w, r)
	if c == nil {
		return
	}
	out, err := c.DeleteStream(r.Context(), r.PathValue("stream"))
	if err != nil {
		upstreamError(w, j.log, err)
		return
	}
	writeRaw(w, out)
}

func (j *jsm) listConsumers(w http.ResponseWriter, r *http.Request) {
	c := j.resolve(w, r)
	if c == nil {
		return
	}
	out, err := c.ListConsumers(r.Context(), r.PathValue("stream"), parseOffset(r))
	if err != nil {
		upstreamError(w, j.log, err)
		return
	}
	writeRaw(w, out)
}

func (j *jsm) consumerInfo(w http.ResponseWriter, r *http.Request) {
	c := j.resolve(w, r)
	if c == nil {
		return
	}
	out, err := c.ConsumerInfo(r.Context(), r.PathValue("stream"), r.PathValue("consumer"))
	if err != nil {
		upstreamError(w, j.log, err)
		return
	}
	writeRaw(w, out)
}

func (j *jsm) metaStepdown(w http.ResponseWriter, r *http.Request) {
	if !requireConfirm(w, r) {
		return
	}
	c := j.resolve(w, r)
	if c == nil {
		return
	}
	out, err := c.MetaLeaderStepdown(r.Context())
	if err != nil {
		upstreamError(w, j.log, err)
		return
	}
	writeRaw(w, out)
}

func (j *jsm) streamStepdown(w http.ResponseWriter, r *http.Request) {
	if !requireConfirm(w, r) {
		return
	}
	c := j.resolve(w, r)
	if c == nil {
		return
	}
	out, err := c.StreamLeaderStepdown(r.Context(), r.PathValue("stream"))
	if err != nil {
		upstreamError(w, j.log, err)
		return
	}
	writeRaw(w, out)
}

func (j *jsm) consumerStepdown(w http.ResponseWriter, r *http.Request) {
	if !requireConfirm(w, r) {
		return
	}
	c := j.resolve(w, r)
	if c == nil {
		return
	}
	out, err := c.ConsumerLeaderStepdown(r.Context(), r.PathValue("stream"), r.PathValue("consumer"))
	if err != nil {
		upstreamError(w, j.log, err)
		return
	}
	writeRaw(w, out)
}

// deleteConsumer applies the ops/protect veto with the default rules before
// it deletes: a consumer that NACK, Terraform or GitOps owns is refused with
// 409 and the reason. There is no override; such a consumer is deleted where
// it is declared. The serve process does not load the ops YAML, so custom
// metadata keys and patterns apply only to the operations commands.
func (j *jsm) deleteConsumer(w http.ResponseWriter, r *http.Request) {
	if !requireConfirm(w, r) {
		return
	}
	c := j.resolve(w, r)
	if c == nil {
		return
	}
	stream, consumer := r.PathValue("stream"), r.PathValue("consumer")
	info, err := c.ConsumerInfo(r.Context(), stream, consumer)
	if err != nil {
		upstreamError(w, j.log, err)
		return
	}
	reason, err := new(protect.Protector).InfoReason(stream, consumer, info)
	var apiErr *nats.APIError
	switch {
	case errors.As(err, &apiErr):
		// The JetStream error (consumer not found, …) passes through as
		// every other NATS reply does; nothing was deleted.
		writeRaw(w, info)
		return
	case err != nil:
		upstreamError(w, j.log, err)
		return
	case reason != "":
		j.log.Warn("refused protected consumer delete", "cluster", r.PathValue("cluster"),
			"stream", stream, "consumer", consumer, "reason", reason)
		writeJSON(w, http.StatusConflict, apiError{
			Message: fmt.Sprintf("consumer %s/%s is protected: %s; delete it where it is declared", stream, consumer, reason),
		})
		return
	}
	out, err := c.DeleteConsumer(r.Context(), stream, consumer)
	if err != nil {
		upstreamError(w, j.log, err)
		return
	}
	writeRaw(w, out)
}
