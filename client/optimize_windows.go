//go:build windows

package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/chlibekp/r6route/client/internal/config"
	"github.com/chlibekp/r6route/client/internal/sysopt"
)

// cmdOptimize installs Windows QoS policies that mark r6route's (and the
// game's) UDP packets with DSCP 46 / Expedited Forwarding. Routers with WMM /
// QoS enabled put EF traffic in the highest priority queue, which cuts
// bufferbloat when someone else in the house is downloading or streaming.
func cmdOptimize(args []string) error {
	fs := flag.NewFlagSet("optimize", flag.ContinueOnError)
	revert := fs.Bool("revert", false, "")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !sysopt.IsAdmin() {
		fmt.Println(stWarn.Render(" administrator rights needed — requesting elevation…"))
		return sysopt.Elevate()
	}
	exe, _ := os.Executable()
	exeName := filepath.Base(exe)
	apps := append([]string{exeName}, config.DefaultProcesses...)
	var ps strings.Builder
	ps.WriteString("$ErrorActionPreference='SilentlyContinue';")
	for _, a := range apps {
		n := "r6route-" + strings.TrimSuffix(strings.ToLower(a), ".exe")
		fmt.Fprintf(&ps, "Remove-NetQosPolicy -Name '%s' -Confirm:$false;", n)
		if !*revert {
			fmt.Fprintf(&ps, "New-NetQosPolicy -Name '%s' -AppPathNameMatchCondition '%s' -IPProtocolMatchCondition UDP -DSCPAction 46 -NetworkProfile All | Out-Null;", n, a)
		}
	}
	out, err := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", ps.String()).CombinedOutput()
	if err != nil {
		return fmt.Errorf("powershell: %v: %s", err, out)
	}
	// Non-domain PCs ignore DSCP from QoS policies unless this is set.
	k, _, err := windowsRegistryCreate(`SYSTEM\CurrentControlSet\Services\Tcpip\QoS`)
	if err == nil {
		if *revert {
			_ = k.DeleteValue("Do not use NLA")
		} else {
			_ = k.SetStringValue("Do not use NLA", "1")
		}
		k.Close()
	}
	if *revert {
		fmt.Println(" " + stOK.Render("✔") + stText.Render(" QoS policies removed"))
		return nil
	}
	for _, a := range apps {
		fmt.Println(" " + stOK.Render("✔") + stText.Render(" DSCP 46 (EF) for ") + stCyan.Render(a))
	}
	fmt.Println(stDim.Render("   takes full effect after a reboot; enable WMM/QoS on your router to benefit."))
	return nil
}
