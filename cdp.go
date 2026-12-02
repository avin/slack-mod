package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

const cdpCallTimeout = 10 * time.Second

// cdpMessage is any message of the Chrome DevTools Protocol: a command, its response or an event.
// With flattened sessions every message of an attached target carries its sessionId.
type cdpMessage struct {
	ID        int64           `json:"id,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *cdpError       `json:"error,omitempty"`
}

type cdpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *cdpError) Error() string {
	return fmt.Sprintf("cdp error %d: %s", e.Code, e.Message)
}

var errCDPClosed = errors.New("cdp connection closed")

// cdpClient is a minimal CDP client over one browser-level WebSocket connection.
type cdpClient struct {
	conn    *websocket.Conn
	writeMu sync.Mutex
	nextID  atomic.Int64

	mu      sync.Mutex
	pending map[int64]chan cdpMessage

	events chan cdpMessage
	done   chan struct{}
}

func dialCDP(url string) (*cdpClient, error) {
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		return nil, err
	}
	// Large pages can produce big messages; there is no reason to cap them.
	conn.SetReadLimit(-1)

	c := &cdpClient{
		conn:    conn,
		pending: make(map[int64]chan cdpMessage),
		events:  make(chan cdpMessage, 256),
		done:    make(chan struct{}),
	}
	go c.readLoop()
	return c, nil
}

// Events delivers protocol events; it is closed when the connection closes.
func (c *cdpClient) Events() <-chan cdpMessage {
	return c.events
}

// Done is closed when the connection closes (for example, when Slack exits).
func (c *cdpClient) Done() <-chan struct{} {
	return c.done
}

func (c *cdpClient) Close() error {
	return c.conn.Close()
}

func (c *cdpClient) readLoop() {
	defer func() {
		close(c.done)
		close(c.events)
	}()

	for {
		var msg cdpMessage
		if err := c.conn.ReadJSON(&msg); err != nil {
			return
		}

		if msg.ID == 0 {
			c.events <- msg
			continue
		}

		c.mu.Lock()
		ch, ok := c.pending[msg.ID]
		delete(c.pending, msg.ID)
		c.mu.Unlock()
		if ok {
			ch <- msg
		}
	}
}

// Call sends a command (to the browser when sessionID is empty, otherwise to that target)
// and decodes its result into result unless result is nil.
func (c *cdpClient) Call(sessionID, method string, params interface{}, result interface{}) error {
	id := c.nextID.Add(1)
	msg := map[string]interface{}{"id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	if sessionID != "" {
		msg["sessionId"] = sessionID
	}

	ch := make(chan cdpMessage, 1)
	c.mu.Lock()
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	c.writeMu.Lock()
	err := c.conn.WriteJSON(msg)
	c.writeMu.Unlock()
	if err != nil {
		return err
	}

	select {
	case resp := <-ch:
		if resp.Error != nil {
			return resp.Error
		}
		if result != nil && len(resp.Result) > 0 {
			return json.Unmarshal(resp.Result, result)
		}
		return nil
	case <-c.done:
		return errCDPClosed
	case <-time.After(cdpCallTimeout):
		return fmt.Errorf("%s: timed out after %s", method, cdpCallTimeout)
	}
}
