package node

// probeAgentScope: Windows has no systemd scopes (agentscope.go).
func probeAgentScope() (bool, int) { return false, 0 }
