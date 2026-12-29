package shim

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// echoBurst has the CLI (cat) print n lines of about size bytes in one go.
func echoBurst(c connectedClient, n, size int) {
	pad := strings.Repeat("x", size)
	for i := range n {
		data, _ := json.Marshal(ClientMsg{Type: "write", Line: fmt.Sprintf(`{"i":%d,"p":%q}`, i, pad)})
		if _, err := c.writer.Write(append(data, '\n')); err != nil {
			return
		}
	}
	c.writer.Flush() //nolint:errcheck
}

// TestHandleClient_BurstReachesSlowReader: far more lines than the queue holds
// while the client is busy all reach it, in order. The last one stands for a
// turn's result: without it the session would run for good.
func TestHandleClient_BurstReachesSlowReader(t *testing.T) {
	ss := setupShimServer(t)
	defer ss.cleanup()
	const n = 3000
	go echoBurst(ss.client, n, 200)
	time.Sleep(200 * time.Millisecond) // the client is busy elsewhere

	ss.client.conn.SetReadDeadline(time.Now().Add(20 * time.Second)) //nolint:errcheck
	var last int64
	for got := 0; got < n; {
		line, err := ss.client.reader.ReadBytes('\n')
		if err != nil {
			t.Fatalf("after %d of %d lines: %v", got, n, err)
		}
		var msg ServerMsg
		if json.Unmarshal(line, &msg) != nil || msg.Type != "stdout" {
			continue
		}
		if got > 0 && msg.Seq != last+1 {
			t.Fatalf("line %d follows %d: lines were dropped", msg.Seq, last)
		}
		last = msg.Seq
		got++
	}
}

// TestHandleClient_StuckReaderLetGo: a client that stops reading is
// disconnected at the write deadline, and the CLI it held back goes on, its
// lines kept for the next client.
func TestHandleClient_StuckReaderLetGo(t *testing.T) {
	old := clientWriteTimeout
	clientWriteTimeout = 200 * time.Millisecond
	defer func() { clientWriteTimeout = old }()
	ss := setupShimServer(t)
	defer ss.cleanup()

	go echoBurst(ss.client, 3000, 200)
	ss.waitHandlerDone(t, "a client that does not read")
	if ss.s.clientAttached.Load() {
		t.Error("the client is still attached")
	}
}
