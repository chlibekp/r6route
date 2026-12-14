package main

import (
	"context"
	"fmt"
	"time"

	"github.com/chlibekp/r6route/client/internal/discord"
	"github.com/chlibekp/r6route/client/internal/tunnel"
)

// discordAppID is the default Discord application used for Rich Presence. CI
// sets it with -ldflags "-X main.discordAppID=..."; "discord_app_id" in
// r6route.json overrides it.
var discordAppID = ""

// Discord allows 5 activity updates per 20 s; once every 15 s is plenty.
const presenceEvery = 15 * time.Second

// runPresence shows the tunnel's state as Discord Rich Presence until ctx
// ends. It quietly retries while Discord isn't running.
func runPresence(ctx context.Context, appID string, eng *tunnel.Engine) {
	var (
		dc      *discord.Client
		last    discord.Activity
		retryAt time.Time
		said    bool
	)
	defer func() {
		if dc == nil {
			return
		}
		// Clear the activity, but never hold up shutdown on a stuck pipe.
		done := make(chan struct{})
		go func() { _ = dc.SetActivity(nil); dc.Close(); close(done) }()
		select {
		case <-done:
		case <-time.After(time.Second):
		}
	}()

	t := time.NewTicker(time.Second)
	defer t.Stop()
	var next time.Time
	for {
		if now := time.Now(); now.After(next) {
			next = now.Add(presenceEvery)
			if dc == nil && now.After(retryAt) {
				c, err := discord.Connect(appID)
				if err != nil {
					retryAt = now.Add(30 * time.Second)
				} else {
					dc, last = c, discord.Activity{}
					if !said {
						eng.Logf("Discord presence on")
						said = true
					}
				}
			}
			if dc != nil {
				a := presence(eng.Snapshot())
				if !a.Equal(last) {
					if err := dc.SetActivity(&a); err != nil {
						dc.Close()
						dc = nil
						retryAt = now.Add(30 * time.Second)
					} else {
						last = a
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func presence(s tunnel.Snapshot) discord.Activity {
	name := s.ServerName
	if name == "" {
		name = "relay"
	}
	game := "Rainbow Six Siege"
	if s.Capture.Mode == "forward" {
		game = "game traffic"
	}
	a := discord.Activity{
		Timestamps: &discord.Timestamps{Start: s.At.Add(-s.Uptime).Unix()},
	}
	switch s.State {
	case tunnel.StateConnected:
		a.State = fmt.Sprintf("via %s · %.0f ms · x%d", name, s.EffRTT, s.Dup)
		live := false
		for _, f := range s.Flows {
			if f.Idle < 5*time.Second {
				live = true
				break
			}
		}
		switch {
		case live:
			a.Details = "Boosting " + game
		case s.Capture.Mode == "windivert" && !s.Capture.Active:
			a.Details = "Waiting for " + game
		default:
			a.Details = "Connected, idle"
		}
	case tunnel.StateReconnecting:
		a.Details, a.State = "Reconnecting…", "via "+name
	default:
		a.Details, a.State = "Connecting…", "via "+name
	}
	return a
}
