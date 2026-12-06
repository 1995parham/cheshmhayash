// Package history keeps a bounded, per-cluster, in-memory time series of
// the JetStream overview, extracted from the overview-cache refreshes the
// server performs anyway. It never talks to NATS: Record consumes the raw
// JSZ reply bytes the cache already fetched, so enabling the feature adds
// zero monitoring requests and zero payload to the overview stream.
//
// Logical resources are deduplicated across per-server replies the same
// way internal/health folds them: every replica reports its copy of a
// stream or consumer, and the copy from the resource's own leader wins
// (else the first one seen). Identity is (cluster, account, stream,
// consumer) — see Key.
package history

import (
	"encoding/json"
	"fmt"
)

// frame is one refresh tick folded to one copy of each logical resource.
type frame struct {
	servers   []serverSample
	streams   []streamSample
	consumers []consumerSample
	totals    totalsSample
	replies   int
}

type serverSample struct {
	name      string
	apiTotal  uint64
	apiErrors uint64
	messages  uint64
	bytes     uint64
	streams   int
	consumers int
}

type streamSample struct {
	account  string
	stream   string
	created  string
	leader   string
	msgs     uint64
	bytes    uint64
	leaderOK bool // the copy came from the stream's leader
}

type consumerSample struct {
	account    string
	stream     string
	consumer   string
	created    string
	leader     string
	pending    uint64
	ackPending uint64
	leaderOK   bool
}

type totalsSample struct {
	messages  uint64
	bytes     uint64
	streams   int
	consumers int
}

// jszReply mirrors the fields of one $SYS.REQ.SERVER.PING.JSZ reply that
// the extractor reads. Verified against a real nats-server (see
// TestJSMOverviewShape): the reply is {server, data} — there is no statsz,
// so NATS-traffic counters and connection gauges are not available here.
type jszReply struct {
	Server struct {
		Name string `json:"name"`
	} `json:"server"`
	Data struct {
		API struct {
			Total  uint64 `json:"total"`
			Errors uint64 `json:"errors"`
		} `json:"api"`
		Messages       uint64 `json:"messages"`
		Bytes          uint64 `json:"bytes"`
		Streams        int    `json:"streams"`
		Consumers      int    `json:"consumers"`
		AccountDetails []struct {
			Name    string `json:"name"`
			Streams []struct {
				Name    string `json:"name"`
				Created string `json:"created"`
				Cluster *struct {
					Leader string `json:"leader"`
				} `json:"cluster"`
				State struct {
					Messages uint64 `json:"messages"`
					Bytes    uint64 `json:"bytes"`
				} `json:"state"`
				Consumers []struct {
					Name    string `json:"name"`
					Created string `json:"created"`
					Cluster *struct {
						Leader string `json:"leader"`
					} `json:"cluster"`
					NumPending    uint64 `json:"num_pending"`
					NumAckPending uint64 `json:"num_ack_pending"`
				} `json:"consumer_detail"`
			} `json:"stream_detail"`
		} `json:"account_details"`
	} `json:"data"`
}

// fold decodes one tick's JSZ replies and collapses the per-server
// duplicates to one sample per logical resource.
func fold(data []byte) (frame, error) {
	var replies []jszReply
	if err := json.Unmarshal(data, &replies); err != nil {
		return frame{}, fmt.Errorf("decode overview: %w", err)
	}

	f := frame{replies: len(replies)}

	// server name → index in f.servers, stream/consumer identity → index.
	serverIdx := make(map[string]int, len(replies))
	streamIdx := make(map[[2]string]int)
	consumerIdx := make(map[[3]string]int)

	for _, r := range replies {
		name := r.Server.Name
		if name == "" {
			continue
		}
		s := serverSample{
			name:      name,
			apiTotal:  r.Data.API.Total,
			apiErrors: r.Data.API.Errors,
			messages:  r.Data.Messages,
			bytes:     r.Data.Bytes,
			streams:   r.Data.Streams,
			consumers: r.Data.Consumers,
		}
		if i, ok := serverIdx[name]; ok {
			f.servers[i] = s // duplicate reply — latest wins
		} else {
			serverIdx[name] = len(f.servers)
			f.servers = append(f.servers, s)
		}

		for _, a := range r.Data.AccountDetails {
			for _, st := range a.Streams {
				sk := [2]string{a.Name, st.Name}
				leaderOK := st.Cluster != nil && st.Cluster.Leader != "" && st.Cluster.Leader == name
				sample := streamSample{
					account:  a.Name,
					stream:   st.Name,
					created:  st.Created,
					leader:   leaderField(st.Cluster),
					msgs:     st.State.Messages,
					bytes:    st.State.Bytes,
					leaderOK: leaderOK,
				}
				if i, ok := streamIdx[sk]; ok {
					// Keep the leader's copy; otherwise keep the first.
					if leaderOK && !f.streams[i].leaderOK {
						f.streams[i] = sample
					}
				} else {
					streamIdx[sk] = len(f.streams)
					f.streams = append(f.streams, sample)
				}

				for _, c := range st.Consumers {
					ck := [3]string{a.Name, st.Name, c.Name}
					cLeader := leaderField(c.Cluster)
					cLeaderOK := c.Cluster != nil && c.Cluster.Leader != "" && c.Cluster.Leader == name
					csample := consumerSample{
						account:    a.Name,
						stream:     st.Name,
						consumer:   c.Name,
						created:    c.Created,
						leader:     cLeader,
						pending:    c.NumPending,
						ackPending: c.NumAckPending,
						leaderOK:   cLeaderOK,
					}
					if i, ok := consumerIdx[ck]; ok {
						if cLeaderOK && !f.consumers[i].leaderOK {
							f.consumers[i] = csample
						}
					} else {
						consumerIdx[ck] = len(f.consumers)
						f.consumers = append(f.consumers, csample)
					}
				}
			}
		}
	}

	// Cluster totals count every logical resource once (folded copies),
	// not the per-replica sums in each server's data block.
	for _, st := range f.streams {
		f.totals.messages += st.msgs
		f.totals.bytes += st.bytes
	}
	f.totals.streams = len(f.streams)
	f.totals.consumers = len(f.consumers)

	return f, nil
}

func leaderField(ci *struct {
	Leader string `json:"leader"`
},
) string {
	if ci == nil {
		return ""
	}
	return ci.Leader
}
