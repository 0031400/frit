// Package protocol defines the v2 plaintext frame format and control messages
// exchanged between a frit-new server and its clients.
package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
)

// Frame types carried in the 1-byte plaintext header of each encrypted frame.
const (
	FrameTypeCtrl byte = 0x01
	FrameTypeData byte = 0x02

	// MaxPayloadSize is the largest payload one frame may carry.
	MaxPayloadSize = 64 * 1024
)

var (
	ErrPayloadTooLarge = errors.New("protocol: payload too large")
	ErrFrameTooShort   = errors.New("protocol: frame too short")
)

func ValidFrameType(t byte) bool {
	return t == FrameTypeCtrl || t == FrameTypeData
}

// Kind identifies a control message type.
type Kind string

const (
	KindLoginReq        Kind = "loginReq"
	KindLoginRes        Kind = "loginRes"
	KindAddTunnelReq    Kind = "addTunnelReq"
	KindAddTunnelRes    Kind = "addTunnelRes"
	KindRemoveTunnelReq Kind = "removeTunnelReq"
	KindRemoveTunnelRes Kind = "removeTunnelRes"
	KindConnectReq      Kind = "connectReq"
	KindConnectRes      Kind = "connectRes"
	KindPing            Kind = "ping"
	KindPong            Kind = "pong"
)

// Message is any control message carried by a CTRL frame.
type Message interface {
	Kind() Kind
}

// TunnelSpec describes one TCP port-forwarding rule without human-assigned names.
type TunnelSpec struct {
	ID         string `json:"id"`
	LocalIP    string `json:"localIP"`
	LocalPort  int    `json:"localPort"`
	RemoteIP   string `json:"remoteIP"`
	RemotePort int    `json:"remotePort"`
	Enabled    bool   `json:"enabled"`
}

// TunnelResult reports whether the server successfully bound a tunnel's remote port.
type TunnelResult struct {
	ID    string `json:"id"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// LoginReq is the first control message on a client's control connection.
type LoginReq struct {
	Type    Kind         `json:"type"`
	Tunnels []TunnelSpec `json:"tunnels"`
}

func (*LoginReq) Kind() Kind { return KindLoginReq }

func NewLoginReq(tunnels []TunnelSpec) *LoginReq {
	return &LoginReq{Type: KindLoginReq, Tunnels: tunnels}
}

// LoginRes answers a LoginReq with a server-assigned sessionId and per-tunnel bind results.
type LoginRes struct {
	Type      Kind           `json:"type"`
	OK        bool           `json:"ok"`
	SessionID string         `json:"sessionId,omitempty"`
	Error     string         `json:"error,omitempty"`
	Results   []TunnelResult `json:"results,omitempty"`
}

func (*LoginRes) Kind() Kind { return KindLoginRes }

// AddTunnelReq asks the server to open a new remote listener dynamically.
type AddTunnelReq struct {
	Type   Kind       `json:"type"`
	ReqID  int        `json:"reqId"`
	Tunnel TunnelSpec `json:"tunnel"`
}

func (*AddTunnelReq) Kind() Kind { return KindAddTunnelReq }

// AddTunnelRes answers an AddTunnelReq.
type AddTunnelRes struct {
	Type  Kind   `json:"type"`
	ReqID int    `json:"reqId"`
	ID    string `json:"id"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

func (*AddTunnelRes) Kind() Kind { return KindAddTunnelRes }

// RemoveTunnelReq asks the server to close an active remote listener.
type RemoveTunnelReq struct {
	Type  Kind   `json:"type"`
	ReqID int    `json:"reqId"`
	ID    string `json:"id"`
}

func (*RemoveTunnelReq) Kind() Kind { return KindRemoveTunnelReq }

// RemoveTunnelRes answers a RemoveTunnelReq.
type RemoveTunnelRes struct {
	Type  Kind   `json:"type"`
	ReqID int    `json:"reqId"`
	ID    string `json:"id"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

func (*RemoveTunnelRes) Kind() Kind { return KindRemoveTunnelRes }

// ConnectReq tells a client that an external connection waits for pairing.
type ConnectReq struct {
	Type     Kind   `json:"type"`
	TunnelID string `json:"tunnelId"`
	TaskID   int    `json:"taskId"`
}

func (*ConnectReq) Kind() Kind { return KindConnectReq }

// ConnectRes is sent by the client as the first message on a fresh data connection.
type ConnectRes struct {
	Type      Kind   `json:"type"`
	OK        bool   `json:"ok"`
	SessionID string `json:"sessionId"`
	TunnelID  string `json:"tunnelId"`
	TaskID    int    `json:"taskId"`
	Error     string `json:"error,omitempty"`
}

func (*ConnectRes) Kind() Kind { return KindConnectRes }

// Ping probes the control connection.
type Ping struct {
	Type Kind `json:"type"`
	ID   int  `json:"id"`
}

func (*Ping) Kind() Kind { return KindPing }

// Pong answers a Ping.
type Pong struct {
	Type Kind `json:"type"`
	ID   int  `json:"id"`
}

func (*Pong) Kind() Kind { return KindPong }

// MarshalControl encodes a control message to JSON bytes.
func MarshalControl(m Message) ([]byte, error) {
	data, err := json.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("protocol: marshal %s: %w", m.Kind(), err)
	}
	if len(data) > MaxPayloadSize {
		return nil, ErrPayloadTooLarge
	}
	return data, nil
}

// DecodeControl parses a JSON control payload into its concrete Message type.
func DecodeControl(payload []byte) (Message, error) {
	var head struct {
		Type Kind `json:"type"`
	}
	if err := json.Unmarshal(payload, &head); err != nil {
		return nil, fmt.Errorf("protocol: invalid control json: %w", err)
	}
	if head.Type == "" {
		return nil, errors.New("protocol: control message missing 'type'")
	}

	var (
		msg Message
		err error
	)
	switch head.Type {
	case KindLoginReq:
		var m LoginReq
		err, msg = json.Unmarshal(payload, &m), &m
	case KindLoginRes:
		var m LoginRes
		err, msg = json.Unmarshal(payload, &m), &m
	case KindAddTunnelReq:
		var m AddTunnelReq
		err, msg = json.Unmarshal(payload, &m), &m
	case KindAddTunnelRes:
		var m AddTunnelRes
		err, msg = json.Unmarshal(payload, &m), &m
	case KindRemoveTunnelReq:
		var m RemoveTunnelReq
		err, msg = json.Unmarshal(payload, &m), &m
	case KindRemoveTunnelRes:
		var m RemoveTunnelRes
		err, msg = json.Unmarshal(payload, &m), &m
	case KindConnectReq:
		var m ConnectReq
		err, msg = json.Unmarshal(payload, &m), &m
	case KindConnectRes:
		var m ConnectRes
		err, msg = json.Unmarshal(payload, &m), &m
	case KindPing:
		var m Ping
		err, msg = json.Unmarshal(payload, &m), &m
	case KindPong:
		var m Pong
		err, msg = json.Unmarshal(payload, &m), &m
	default:
		return nil, fmt.Errorf("protocol: unknown control type %q", head.Type)
	}
	if err != nil {
		return nil, fmt.Errorf("protocol: decode %s: %w", head.Type, err)
	}
	return msg, nil
}
