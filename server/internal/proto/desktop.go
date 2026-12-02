package proto

import "time"

// Desktop is a Linux computer's own desktop over VNC (#18142, docs/extensions/computer-use.md "Linux desktops"): an
// RFB server (TigerVNC, x11vnc, wayvnc…) its node found on the loopback 127.0.0.1:5900. It needs no plugin: the
// manager sets it while the screen-share module is on and the computer runs Linux, and the app then offers VNC
// over the same authorized relay as a Mac's Screen Sharing (…/ports/{port}/connect). Nothing Mac-specific comes with it:
// no Cua Driver, no displays, no video channel, no unlock.
//
// What it reports is the RFB handshake only, read before any sign-in: whether a server greeted, its version and the
// security types it offered. The node never signs in, so it says nothing about whether a sign-in or the first frame
// works, and no password is ever part of it.
type Desktop struct {
	// VNC: an RFB server greeted on the node's loopback when last asked.
	VNC bool `json:"vnc"`
	// Port: the loopback port it greeted on, set with VNC: the one the node is configured with
	// (PERSONA_DESKTOP_VNC_PORT), else the first of 5900-5909 that answered. The app opens the relay to this port
	// (…/ports/{port}/connect), and the hub allows that port and no other for it. 0 (absent) reads as 5900.
	Port int `json:"port,omitempty"`
	// Version: its greeting without the newline ("RFB 003.008"); empty when none greeted.
	Version string `json:"version,omitempty"`
	// SecurityTypes: the RFB security types it offered (1 None, 2 VNC Authentication, 19 VeNCrypt, 30 Apple Remote
	// Desktop…), in its order; empty when it offered none it would name (its refusal) or none greeted.
	SecurityTypes []int `json:"security_types,omitempty"`
	// Checked: when the node looked.
	Checked time.Time `json:"checked,omitzero"`
}
