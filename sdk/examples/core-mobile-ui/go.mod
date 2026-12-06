module coremobileui

go 1.24

require github.com/nwverse/persona/sdk/go v0.0.0

// In this repository the extension builds against the SDK beside it.
replace github.com/nwverse/persona/sdk/go => ../../go
