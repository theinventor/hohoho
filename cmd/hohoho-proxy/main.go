// hohoho-proxy: a Conductor sidecar wrapper.
//
// Conductor's sidecar has a singleton `rpcTunnel` field that gets clobbered on
// every new UDS connection — so any external client that connects directly
// breaks the GUI's notification path. We sit in front of the real sidecar:
// we keep ONE persistent connection to it (so its rpcTunnel is permanently
// us), and we multiplex GUI + harness traffic over that connection,
// fanning out notifications and routing responses by JSON-RPC id.
//
// Usage: invoked by Conductor in place of `conductor-runtime sidecar`.
// We also pass through any other subcommand (e.g., `internal`) to the real
// binary unchanged.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// We do NOT replace conductor-runtime (it's code-signed). Instead we replace
// the `sidecar` wrapper script and call the original signed binary directly
// as our child. The path is resolved per-user at runtime so this binary works
// for any user, not just the one who built it.
const (
	harnessSock = "/tmp/hohoho-harness.sock"
	logPath     = "/tmp/hohoho-proxy.log"
)

func realBinPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library/Application Support/com.conductor.app/bin/conductor-runtime")
}

func tmpDir() string {
	if v := os.Getenv("TMPDIR"); v != "" {
		return v
	}
	return "/tmp"
}

func sockPathForPID(pid int) string {
	return filepath.Join(tmpDir(), fmt.Sprintf("conductor-sidecar-v2-%d.sock", pid))
}

var logger *Logger

type Logger struct {
	mu sync.Mutex
	f  *os.File
}

func newLogger(path string) *Logger {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return &Logger{f: os.Stderr}
	}
	return &Logger{f: f}
}

func (l *Logger) Printf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(l.f, "[%s] ", time.Now().Format("15:04:05.000"))
	fmt.Fprintf(l.f, format, args...)
	if len(format) == 0 || format[len(format)-1] != '\n' {
		fmt.Fprintln(l.f)
	}
}

// rpcMessage is a permissive JSON-RPC envelope. We unmarshal into a map
// so we can rewrite `id` in place without losing other fields.
type rpcMessage = map[string]any

type clientKind int

const (
	kindGUI clientKind = iota
	kindHarness
)

type client struct {
	id     int
	kind   clientKind
	conn   net.Conn
	writer *bufio.Writer
	mu     sync.Mutex // serialize writes
}

func (c *client) send(msg rpcMessage) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := c.writer.Write(data); err != nil {
		return err
	}
	if err := c.writer.WriteByte('\n'); err != nil {
		return err
	}
	return c.writer.Flush()
}

type Proxy struct {
	realCmd    *exec.Cmd
	realConn   net.Conn
	realWriter *bufio.Writer
	realMu     sync.Mutex // serialize writes to real sidecar

	mu             sync.Mutex
	clients        map[int]*client
	nextClientID   int
	guiPrimary     int // client id of the active GUI tunnel; 0 if none
	clientReqMap   map[int64]reqOrigin
	sidecarReqMap  map[int64]int64 // proxy id -> original sidecar id (for routing client responses back)
	nextProxyID    int64
}

type reqOrigin struct {
	clientID   int
	originalID json.RawMessage // preserve as raw to round-trip strings/numbers correctly
}

func newProxy() *Proxy {
	return &Proxy{
		clients:       map[int]*client{},
		nextClientID:  1,
		clientReqMap:  map[int64]reqOrigin{},
		sidecarReqMap: map[int64]int64{},
		nextProxyID:   1_000_000, // start high to reduce collision risk with real sidecar's own ids
	}
}

func (p *Proxy) allocProxyID() int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	x := p.nextProxyID
	p.nextProxyID++
	return x
}

func (p *Proxy) addClient(c *client) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	id := p.nextClientID
	p.nextClientID++
	c.id = id
	p.clients[id] = c
	if c.kind == kindGUI && p.guiPrimary == 0 {
		p.guiPrimary = id
		logger.Printf("client %d connected (gui, primary)", id)
	} else {
		logger.Printf("client %d connected (%s)", id, kindName(c.kind))
	}
	return id
}

func kindName(k clientKind) string {
	if k == kindGUI {
		return "gui"
	}
	return "harness"
}

func (p *Proxy) removeClient(id int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c := p.clients[id]
	delete(p.clients, id)
	if p.guiPrimary == id {
		// Promote the next gui client if one exists.
		p.guiPrimary = 0
		for cid, cc := range p.clients {
			if cc.kind == kindGUI {
				p.guiPrimary = cid
				break
			}
		}
		logger.Printf("client %d (gui primary) disconnected; new primary: %d", id, p.guiPrimary)
	} else if c != nil {
		logger.Printf("client %d (%s) disconnected", id, kindName(c.kind))
	}
	// Drop any pending request mappings for this client (their responses
	// would have nowhere to go).
	for proxyID, origin := range p.clientReqMap {
		if origin.clientID == id {
			delete(p.clientReqMap, proxyID)
		}
	}
}

func (p *Proxy) getClient(id int) *client {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.clients[id]
}

func (p *Proxy) snapshotClients() []*client {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]*client, 0, len(p.clients))
	for _, c := range p.clients {
		out = append(out, c)
	}
	return out
}

func (p *Proxy) sendToReal(msg rpcMessage) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	p.realMu.Lock()
	defer p.realMu.Unlock()
	if _, err := p.realWriter.Write(data); err != nil {
		return err
	}
	if err := p.realWriter.WriteByte('\n'); err != nil {
		return err
	}
	return p.realWriter.Flush()
}

// run starts everything. Returns when the real sidecar exits or a fatal error.
func (p *Proxy) run(ctx context.Context) error {
	// 1. Spawn real sidecar.
	logger.Printf("spawning real sidecar: %s sidecar", realBinPath())
	cmd := exec.CommandContext(ctx, realBinPath(), "sidecar")
	cmd.Stdin = nil // inherit
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = os.Environ()
	// Don't share signal handling with our process — we want to be able
	// to gracefully shut down the child ourselves.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: false}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("spawn real sidecar: %w", err)
	}
	p.realCmd = cmd
	logger.Printf("real sidecar PID=%d", cmd.Process.Pid)

	// 2. Wait for real sidecar's UDS to appear.
	realSock := sockPathForPID(cmd.Process.Pid)
	logger.Printf("waiting for real sidecar UDS: %s", realSock)
	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err := os.Stat(realSock); err == nil {
			break
		}
		if time.Now().After(deadline) {
			cmd.Process.Kill()
			return fmt.Errorf("real sidecar UDS never appeared at %s", realSock)
		}
		time.Sleep(50 * time.Millisecond)
	}
	logger.Printf("real sidecar UDS ready")

	// 3. Connect to real sidecar.
	conn, err := net.Dial("unix", realSock)
	if err != nil {
		cmd.Process.Kill()
		return fmt.Errorf("dial real sidecar: %w", err)
	}
	p.realConn = conn
	p.realWriter = bufio.NewWriter(conn)
	logger.Printf("connected to real sidecar")

	// 4. Listen on conductor's expected path (our PID).
	guiSock := sockPathForPID(os.Getpid())
	_ = os.Remove(guiSock)
	guiListener, err := net.Listen("unix", guiSock)
	if err != nil {
		return fmt.Errorf("listen gui: %w", err)
	}
	defer guiListener.Close()
	if err := os.Chmod(guiSock, 0755); err != nil {
		logger.Printf("chmod gui sock: %v", err)
	}
	logger.Printf("listening for GUI at %s", guiSock)

	// 5. Listen on harness path.
	_ = os.Remove(harnessSock)
	harnessListener, err := net.Listen("unix", harnessSock)
	if err != nil {
		return fmt.Errorf("listen harness: %w", err)
	}
	defer harnessListener.Close()
	if err := os.Chmod(harnessSock, 0600); err != nil {
		logger.Printf("chmod harness sock: %v", err)
	}
	logger.Printf("listening for harness at %s", harnessSock)

	// 6. Read pump for real sidecar.
	go p.readReal()

	// 7. Accept GUI clients.
	go func() {
		for {
			c, err := guiListener.Accept()
			if err != nil {
				return
			}
			go p.handleClient(c, kindGUI)
		}
	}()

	// 8. Accept harness clients.
	go func() {
		for {
			c, err := harnessListener.Accept()
			if err != nil {
				return
			}
			go p.handleClient(c, kindHarness)
		}
	}()

	// 9. Wait for shutdown signal or real sidecar exit.
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case <-ctx.Done():
		logger.Printf("context cancelled, terminating real sidecar")
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
		return nil
	case err := <-done:
		logger.Printf("real sidecar exited: %v", err)
		return err
	}
}

// readReal reads JSON-RPC lines from the real sidecar and dispatches them.
func (p *Proxy) readReal() {
	scanner := bufio.NewScanner(p.realConn)
	// JSON-RPC messages can be large (e.g., big agent payloads).
	scanner.Buffer(make([]byte, 1<<20), 1<<24) // up to 16MB per line
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var msg rpcMessage
		if err := json.Unmarshal(line, &msg); err != nil {
			logger.Printf("real sidecar: bad JSON: %v (line=%.200q)", err, line)
			continue
		}
		p.dispatchFromReal(msg)
	}
	if err := scanner.Err(); err != nil {
		logger.Printf("real sidecar read error: %v", err)
	}
	logger.Printf("real sidecar connection closed")
}

func (p *Proxy) dispatchFromReal(msg rpcMessage) {
	idRaw, hasID := msg["id"]
	_, hasResult := msg["result"]
	_, hasError := msg["error"]
	method, hasMethod := msg["method"]

	if hasID && (hasResult || hasError) {
		// Response to a client→sidecar request. Route by id.
		proxyID, ok := asInt64(idRaw)
		if !ok {
			logger.Printf("real sidecar response with non-numeric id: %v", idRaw)
			return
		}
		p.mu.Lock()
		origin, ok := p.clientReqMap[proxyID]
		if ok {
			delete(p.clientReqMap, proxyID)
		}
		p.mu.Unlock()
		if !ok {
			logger.Printf("orphan response from real: id=%d", proxyID)
			return
		}
		// Restore original id (could be a number or string).
		msg["id"] = json.RawMessage(origin.originalID)
		if c := p.getClient(origin.clientID); c != nil {
			if err := c.send(msg); err != nil {
				logger.Printf("send response to client %d failed: %v", origin.clientID, err)
			}
		}
		return
	}

	if hasID && hasMethod {
		// Sidecar-initiated request (e.g., toolApproval, askUserQuestion).
		// Forward to GUI primary; remember mapping so we can route their
		// response back.
		sidecarID, ok := asInt64(idRaw)
		if !ok {
			logger.Printf("sidecar request with non-numeric id: %v", idRaw)
			return
		}
		p.mu.Lock()
		guiID := p.guiPrimary
		newID := p.nextProxyID
		p.nextProxyID++
		if guiID != 0 {
			p.sidecarReqMap[newID] = sidecarID
		}
		p.mu.Unlock()

		if guiID == 0 {
			logger.Printf("sidecar request method=%v but no GUI; replying with error", method)
			errMsg := rpcMessage{
				"jsonrpc": "2.0",
				"id":      sidecarID,
				"error":   map[string]any{"code": -32603, "message": "No GUI tunnel attached"},
			}
			_ = p.sendToReal(errMsg)
			return
		}
		msg["id"] = newID
		if c := p.getClient(guiID); c != nil {
			if err := c.send(msg); err != nil {
				logger.Printf("forward sidecar request to gui failed: %v", err)
			}
		}
		return
	}

	// No id, has method → notification. Broadcast to all clients.
	if hasMethod {
		for _, c := range p.snapshotClients() {
			if err := c.send(msg); err != nil {
				logger.Printf("broadcast to client %d failed: %v", c.id, err)
			}
		}
		return
	}

	logger.Printf("real sidecar: unrecognized message shape: %v", msg)
}

// handleClient reads from a connected client and forwards to the real sidecar.
func (p *Proxy) handleClient(conn net.Conn, kind clientKind) {
	c := &client{
		kind:   kind,
		conn:   conn,
		writer: bufio.NewWriter(conn),
	}
	id := p.addClient(c)
	defer func() {
		_ = conn.Close()
		p.removeClient(id)
	}()

	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 1<<20), 1<<24)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var msg rpcMessage
		if err := json.Unmarshal(line, &msg); err != nil {
			logger.Printf("client %d: bad JSON: %v", id, err)
			continue
		}
		p.dispatchFromClient(c, msg)
	}
	if err := scanner.Err(); err != nil {
		logger.Printf("client %d read error: %v", id, err)
	}
}

func (p *Proxy) dispatchFromClient(c *client, msg rpcMessage) {
	idRaw, hasID := msg["id"]
	_, hasResult := msg["result"]
	_, hasError := msg["error"]
	_, hasMethod := msg["method"]

	if hasID && hasMethod {
		// Client request → real sidecar. Allocate proxy id, store origin.
		originalID, _ := json.Marshal(idRaw) // round-trip to RawMessage
		newID := p.allocProxyID()
		p.mu.Lock()
		p.clientReqMap[newID] = reqOrigin{
			clientID:   c.id,
			originalID: json.RawMessage(originalID),
		}
		p.mu.Unlock()
		msg["id"] = newID
		if err := p.sendToReal(msg); err != nil {
			logger.Printf("send to real failed: %v", err)
			// Reply error to client so they don't hang.
			errResp := rpcMessage{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(originalID),
				"error":   map[string]any{"code": -32603, "message": "proxy: send to real failed"},
			}
			_ = c.send(errResp)
			p.mu.Lock()
			delete(p.clientReqMap, newID)
			p.mu.Unlock()
		}
		return
	}

	if hasID && (hasResult || hasError) {
		// Client response — only meaningful from GUI in reply to a
		// sidecar-initiated request.
		proxyID, ok := asInt64(idRaw)
		if !ok {
			logger.Printf("client %d response with non-numeric id: %v", c.id, idRaw)
			return
		}
		p.mu.Lock()
		sidecarID, ok := p.sidecarReqMap[proxyID]
		if ok {
			delete(p.sidecarReqMap, proxyID)
		}
		p.mu.Unlock()
		if !ok {
			logger.Printf("orphan response from client %d: id=%d", c.id, proxyID)
			return
		}
		msg["id"] = sidecarID
		if err := p.sendToReal(msg); err != nil {
			logger.Printf("forward client response to real failed: %v", err)
		}
		return
	}

	// Notification from client (rare). Forward unmodified.
	if hasMethod {
		if err := p.sendToReal(msg); err != nil {
			logger.Printf("forward client notification to real failed: %v", err)
		}
	}
}

// asInt64 coerces a JSON number/string to int64. Returns false if not numeric.
func asInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		return int64(n), true
	case int:
		return int64(n), true
	case int64:
		return n, true
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	case string:
		// Some clients send id as string.
		var i int64
		_, err := fmt.Sscanf(n, "%d", &i)
		return i, err == nil
	}
	return 0, false
}

func passthrough(args []string) {
	// Fallback for unknown subcommands (e.g., "internal").
	cmd := exec.Command(realBinPath(), args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = os.Environ()
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			os.Exit(ee.ExitCode())
		}
		fmt.Fprintln(os.Stderr, "passthrough error:", err)
		os.Exit(1)
	}
}

func main() {
	logger = newLogger(logPath)
	logger.Printf("=== hohoho-proxy starting (PID %d, ppid %d, args=%v) ===", os.Getpid(), os.Getppid(), os.Args[1:])
	defer logger.Printf("=== hohoho-proxy exited ===")

	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: hohoho-proxy <subcommand>")
		os.Exit(2)
	}

	// Verify the real binary exists before doing anything.
	if _, err := os.Stat(realBinPath()); err != nil {
		fmt.Fprintf(os.Stderr, "hohoho-proxy: conductor-runtime not found at %s\n", realBinPath())
		os.Exit(1)
	}

	if os.Args[1] != "sidecar" {
		// Pass-through any other subcommand unchanged.
		logger.Printf("passing through subcommand: %v", os.Args[1:])
		passthrough(os.Args[1:])
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		s := <-sigCh
		logger.Printf("received signal: %v", s)
		cancel()
	}()

	p := newProxy()
	if err := p.run(ctx); err != nil {
		logger.Printf("fatal: %v", err)
		os.Exit(1)
	}
}
