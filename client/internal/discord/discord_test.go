//go:build !windows

package discord

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"path/filepath"
	"testing"
)

// fakeDiscord answers the handshake with READY and every command with a
// response, recording the commands it saw.
func fakeDiscord(t *testing.T) (cmds chan map[string]any, handshake chan map[string]any) {
	dir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", dir)
	ln, err := net.Listen("unix", filepath.Join(dir, "discord-ipc-0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	cmds, handshake = make(chan map[string]any, 8), make(chan map[string]any, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		send := func(op uint32, v any) {
			b, _ := json.Marshal(v)
			var h [8]byte
			binary.LittleEndian.PutUint32(h[0:], op)
			binary.LittleEndian.PutUint32(h[4:], uint32(len(b)))
			c.Write(append(h[:], b...))
		}
		for {
			var h [8]byte
			if _, err := io.ReadFull(c, h[:]); err != nil {
				return
			}
			body := make([]byte, binary.LittleEndian.Uint32(h[4:]))
			if _, err := io.ReadFull(c, body); err != nil {
				return
			}
			var m map[string]any
			json.Unmarshal(body, &m)
			if binary.LittleEndian.Uint32(h[0:]) == opHandshake {
				handshake <- m
				send(opPing, map[string]any{}) // must be answered transparently
				send(opFrame, map[string]any{"cmd": "DISPATCH", "evt": "READY"})
				continue
			}
			if binary.LittleEndian.Uint32(h[0:]) == opPong {
				continue
			}
			cmds <- m
			send(opFrame, map[string]any{"cmd": m["cmd"], "nonce": m["nonce"], "evt": nil})
		}
	}()
	return cmds, handshake
}

func TestSetActivity(t *testing.T) {
	cmds, hs := fakeDiscord(t)
	c, err := Connect("123456")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if h := <-hs; h["client_id"] != "123456" || h["v"] != float64(1) {
		t.Fatalf("handshake = %v", h)
	}

	if err := c.SetActivity(&Activity{Details: "Boosting", State: "via Frankfurt", Timestamps: &Timestamps{Start: 42}}); err != nil {
		t.Fatal(err)
	}
	m := <-cmds
	act := m["args"].(map[string]any)["activity"].(map[string]any)
	if m["cmd"] != "SET_ACTIVITY" || act["details"] != "Boosting" || act["state"] != "via Frankfurt" ||
		act["timestamps"].(map[string]any)["start"] != float64(42) {
		t.Fatalf("set = %v", m)
	}

	if err := c.SetActivity(nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := (<-cmds)["args"].(map[string]any)["activity"]; ok {
		t.Fatal("clearing should send no activity")
	}
}

func TestNotRunning(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("TMPDIR", t.TempDir())
	if _, err := Connect("1"); err == nil {
		t.Skip("a real Discord seems to be running")
	}
}
