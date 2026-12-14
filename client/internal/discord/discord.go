// Package discord is a minimal Discord Rich Presence client. It talks to the
// local Discord app over its IPC pipe (\\.\pipe\discord-ipc-N on Windows, a
// unix socket elsewhere) and only implements what r6route needs: handshake,
// SET_ACTIVITY and clearing the activity.
package discord

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
)

const (
	opHandshake = 0
	opFrame     = 1
	opClose     = 2
	opPing      = 3
	opPong      = 4

	maxFrame = 64 << 10
)

// Activity is the presence shown on the user's profile. Empty fields are left out.
type Activity struct {
	Details    string      `json:"details,omitempty"`
	State      string      `json:"state,omitempty"`
	Timestamps *Timestamps `json:"timestamps,omitempty"`
}

type Timestamps struct {
	Start int64 `json:"start,omitempty"` // unix seconds: Discord shows "xx:xx elapsed"
}

// Equal reports whether a and b would show the same presence.
func (a Activity) Equal(b Activity) bool {
	if a.Details != b.Details || a.State != b.State || (a.Timestamps == nil) != (b.Timestamps == nil) {
		return false
	}
	return a.Timestamps == nil || *a.Timestamps == *b.Timestamps
}

// Client is one IPC connection to Discord. It is safe for concurrent use.
type Client struct {
	mu   sync.Mutex
	conn io.ReadWriteCloser
}

// Connect finds a running Discord and performs the handshake for appID (the
// "Application ID" from the Discord developer portal).
func Connect(appID string) (*Client, error) {
	if appID == "" {
		return nil, errors.New("no Discord application id")
	}
	var lastErr error = errors.New("Discord is not running")
	for i := 0; i < 10; i++ {
		conn, err := dial(i)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				lastErr = err
			}
			continue
		}
		c := &Client{conn: conn}
		if err := c.handshake(appID); err != nil {
			conn.Close()
			lastErr = err
			continue
		}
		return c, nil
	}
	return nil, lastErr
}

func (c *Client) handshake(appID string) error {
	if err := c.write(opHandshake, map[string]any{"v": 1, "client_id": appID}); err != nil {
		return err
	}
	_, err := c.read() // READY
	return err
}

// SetActivity replaces the presence. A nil activity clears it.
func (c *Client) SetActivity(a *Activity) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	args := map[string]any{"pid": os.Getpid()}
	if a != nil {
		args["activity"] = a
	}
	if err := c.write(opFrame, map[string]any{"cmd": "SET_ACTIVITY", "args": args, "nonce": nonce()}); err != nil {
		return err
	}
	resp, err := c.read()
	if err != nil {
		return err
	}
	var r struct {
		Evt  string `json:"evt"`
		Data struct {
			Message string `json:"message"`
		} `json:"data"`
	}
	if json.Unmarshal(resp, &r) == nil && r.Evt == "ERROR" {
		return fmt.Errorf("discord: %s", r.Data.Message)
	}
	return nil
}

func (c *Client) Close() error { return c.conn.Close() }

func (c *Client) write(op uint32, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	buf := make([]byte, 8+len(body))
	binary.LittleEndian.PutUint32(buf[0:], op)
	binary.LittleEndian.PutUint32(buf[4:], uint32(len(body)))
	copy(buf[8:], body)
	_, err = c.conn.Write(buf)
	return err
}

// read returns the next data frame, answering pings on the way.
func (c *Client) read() ([]byte, error) {
	for {
		var hdr [8]byte
		if _, err := io.ReadFull(c.conn, hdr[:]); err != nil {
			return nil, err
		}
		op, n := binary.LittleEndian.Uint32(hdr[0:]), binary.LittleEndian.Uint32(hdr[4:])
		if n > maxFrame {
			return nil, fmt.Errorf("discord: frame too large (%d bytes)", n)
		}
		body := make([]byte, n)
		if _, err := io.ReadFull(c.conn, body); err != nil {
			return nil, err
		}
		switch op {
		case opFrame:
			return body, nil
		case opPing:
			if err := c.writeRaw(opPong, body); err != nil {
				return nil, err
			}
		case opClose:
			var r struct {
				Message string `json:"message"`
			}
			_ = json.Unmarshal(body, &r)
			return nil, fmt.Errorf("discord closed the connection: %s", r.Message)
		}
	}
}

func (c *Client) writeRaw(op uint32, body []byte) error {
	buf := make([]byte, 8+len(body))
	binary.LittleEndian.PutUint32(buf[0:], op)
	binary.LittleEndian.PutUint32(buf[4:], uint32(len(body)))
	copy(buf[8:], body)
	_, err := c.conn.Write(buf)
	return err
}

func nonce() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
