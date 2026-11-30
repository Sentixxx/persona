// Package runnerproto defines the node-local runner_v1 frames and runtime metadata.
// It carries no conversation business state or IO implementation.
//
//persona:layer contract
package runnerproto

const Protocol = "runner_v1"

// Config is the node-local hosting option. Its zero value preserves legacy spawning.
type Config struct {
	RunnerHost bool `json:"runner_host"`
}

type Metadata struct {
	Conv           string `json:"conv"`
	PID            int    `json:"pid"`
	ChildPID       int    `json:"child_pid,omitempty"`
	ChildStartTime string `json:"child_start_time,omitempty"`
	StartTime      string `json:"start_time"`
	RunnerProtocol string `json:"runner_protocol"`
	BinaryVersion  string `json:"binary_version"`
	Socket         string `json:"socket"`
}

type Handshake struct {
	Conv      string `json:"conv"`
	PID       int    `json:"pid"`
	StartTime string `json:"start_time"`
	Protocol  string `json:"protocol"`
	LastSeq   uint64 `json:"last_seq"`
}

type RequestType string

const (
	RequestCache     RequestType = "cache"
	RequestInput     RequestType = "input"
	RequestSignal    RequestType = "signal"
	RequestHeartbeat RequestType = "heartbeat"
	RequestIdle      RequestType = "idle"
	RequestExitIdle  RequestType = "exit_idle"
)

type Request struct {
	Type   RequestType `json:"type"`
	Token  string      `json:"token,omitempty"`
	Data   []byte      `json:"data,omitempty"`
	Signal string      `json:"signal,omitempty"`
	Idle   bool        `json:"idle,omitempty"`
}

type EventType string

const (
	EventCache     EventType = "cache"
	EventReady     EventType = "ready"
	EventOutput    EventType = "output"
	EventHeartbeat EventType = "heartbeat"
	EventError     EventType = "error"
	EventExit      EventType = "exit"
)

type Event struct {
	Type      EventType `json:"type"`
	Token     string    `json:"token,omitempty"`
	Seq       uint64    `json:"seq,omitempty"`
	ExitCode  int       `json:"exit_code,omitempty"`
	Discarded bool      `json:"discarded,omitempty"`
	Tripped   bool      `json:"tripped,omitempty"`
	Stream    string    `json:"stream,omitempty"`
	Data      []byte    `json:"data,omitempty"`
	// Message carries the diagnostic for EventError or EventExit in the runner_v1 error field.
	Message string `json:"error,omitempty"`
}

func (m Metadata) Handshake(last uint64) Handshake {
	return Handshake{m.Conv, m.PID, m.StartTime, m.RunnerProtocol, last}
}
