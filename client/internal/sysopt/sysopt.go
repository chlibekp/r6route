// Package sysopt applies OS scheduling tweaks that cut latency spikes.
package sysopt

// Applied lists the tweaks that were successfully applied (for the UI).
var Applied []string

func note(s string) { Applied = append(Applied, s) }
