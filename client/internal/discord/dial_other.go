//go:build !windows

package discord

import (
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"
)

func dial(i int) (io.ReadWriteCloser, error) {
	name := fmt.Sprintf("discord-ipc-%d", i)
	var dirs []string
	for _, env := range []string{"XDG_RUNTIME_DIR", "TMPDIR", "TMP", "TEMP"} {
		if d := os.Getenv(env); d != "" {
			dirs = append(dirs, d)
		}
	}
	dirs = append(dirs, "/tmp")
	for _, d := range dirs {
		// plain install, Flatpak, Snap
		for _, sub := range []string{"", "app/com.discordapp.Discord", "snap.discord"} {
			p := filepath.Join(d, sub, name)
			if _, err := os.Stat(p); err != nil {
				continue
			}
			if c, err := net.DialTimeout("unix", p, time.Second); err == nil {
				return c, nil
			}
		}
	}
	return nil, os.ErrNotExist
}
