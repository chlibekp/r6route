//go:build !windows

package main

import "fmt"

func cmdOptimize(args []string) error {
	fmt.Println(stText.Render(" optimize is Windows-only. On Linux/macOS mark traffic with DSCP EF via your firewall,"))
	fmt.Println(stText.Render(" e.g. nftables: ") + stDim.Render("ip dscp set ef for udp to the relay ports."))
	return nil
}
