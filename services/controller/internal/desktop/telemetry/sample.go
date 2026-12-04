// Package telemetry samples the counters of the listeners the desktop controller serves. It reads
// what the listeners already count in memory: no helper command and no file per sample.
package telemetry

import "time"

// Counters are one listener's counts since it started. Bytes are those of every stream it opened on
// the tunnel side, its DNS streams included: neither the client's TCP bytes nor the VPN's.
type Counters struct {
	ActiveConnections int64 `json:"active_connections"`
	Accepted          int64 `json:"accepted"`
	Failures          int64 `json:"failures"`
	BytesSent         int64 `json:"bytes_sent"`     // written to the tunnel: the upload
	BytesReceived     int64 `json:"bytes_received"` // read from the tunnel for the clients: the download
}

// Reading is what the source reports for one served listener.
type Reading struct {
	ListenerID string
	EndpointID string
	ProfileID  string
	RuntimeID  string
	Protocol   string

	Counters
}

// Sample is one listener's counters as read at SampledAt.
type Sample struct {
	ListenerID string    `json:"listener_id"`
	SampledAt  time.Time `json:"sampled_at"`

	Counters
}
