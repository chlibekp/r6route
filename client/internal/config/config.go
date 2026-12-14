// Package config loads and saves r6route.json.
package config

import (
	"encoding/json"
	"os"
	"path/filepath"
)

type Server struct {
	Name string `json:"name"`
	Addr string `json:"addr"` // host:port
}

type Config struct {
	Servers []Server `json:"servers"`
	Key     string   `json:"key"`

	// Parallel UDP paths to the relay (1-8). More paths = more route diversity.
	Paths int `json:"paths"`
	// Copies of every packet (1 = off). 2 is the sweet spot; 3+ for bad Wi-Fi / 4G.
	Dup int `json:"dup"`
	// Local IPv4 addresses to spread paths over, e.g. Ethernet + Wi-Fi + phone tether.
	Bind []string `json:"bind,omitempty"`
	// Executable names whose UDP traffic gets accelerated.
	Processes []string `json:"processes"`

	PingIntervalMs  int  `json:"ping_interval_ms"`
	HighPriority    bool `json:"high_priority"`
	TimerResolution bool `json:"timer_resolution"`

	// Show r6route's status as Discord Rich Presence.
	DiscordPresence bool `json:"discord_presence"`
	// Discord application id for the presence (blank = the one built in).
	DiscordAppID string `json:"discord_app_id,omitempty"`
}

var DefaultProcesses = []string{
	"RainbowSix.exe", "RainbowSix_Vulkan.exe", "RainbowSix_DX11.exe", "RainbowSix_BE.exe",
}

func Default() Config {
	return Config{
		Paths:           4,
		Dup:             2,
		Processes:       DefaultProcesses,
		PingIntervalMs:  50,
		HighPriority:    true,
		TimerResolution: true,
		DiscordPresence: true,
	}
}

// DefaultPath is r6route.json next to the executable.
func DefaultPath() string {
	exe, err := os.Executable()
	if err != nil {
		return "r6route.json"
	}
	return filepath.Join(filepath.Dir(exe), "r6route.json")
}

func Load(path string) (Config, error) {
	c := Default()
	b, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, err
	}
	if len(c.Processes) == 0 {
		c.Processes = DefaultProcesses
	}
	if c.PingIntervalMs <= 0 {
		c.PingIntervalMs = 50
	}
	return c, nil
}

func Save(path string, c Config) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}
