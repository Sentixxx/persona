package proto

// FeatureTerminalFit advertises terminal_subscribe with control and fit: a terminal no host streams (Orca's) takes the
// app's size while the app drives it, the hub answers terminal_control "fitted", and the app reads the screen at that
// size (docs/integrations/terminal.md "32. Orca terminals at the phone's size").
const FeatureTerminalFit = "terminal_fit"

func init() { Features = append(Features, FeatureTerminalFit) }
