//go:build e2e

package harness

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os/exec"
	"strconv"
	"sync"
	"time"
)

// PortForward is a running kubectl port-forward. Stop terminates the process;
// a reused forward (the port was already open when it was requested) has
// nothing to stop.
type PortForward struct {
	LocalPort int

	cmd    *exec.Cmd
	cancel context.CancelFunc
	output *bytes.Buffer

	waitOnce sync.Once
	waitErr  error
	waitDone chan struct{}
}

// StartPortForward forwards localPort to remotePort of target (e.g.
// "svc/postgres" or "pod/relay-abc") in namespace. If localPort already accepts
// connections, an existing forward (make forwards, another test) is reused.
func StartPortForward(ctx context.Context, k *Kube, namespace, target string, localPort, remotePort int) (*PortForward, error) {
	if tcpOpen(localPort, 300*time.Millisecond) {
		return &PortForward{LocalPort: localPort}, nil
	}

	pfCtx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(pfCtx, k.Kubectl, "-n", namespace, "port-forward", target,
		fmt.Sprintf("%d:%d", localPort, remotePort))
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("start port-forward %s: %w", target, err)
	}

	pf := &PortForward{
		LocalPort: localPort,
		cmd:       cmd,
		cancel:    cancel,
		output:    &output,
		waitDone:  make(chan struct{}),
	}
	go func() {
		err := cmd.Wait()
		pf.waitOnce.Do(func() {
			pf.waitErr = err
			close(pf.waitDone)
		})
	}()

	deadline := time.Now().Add(30 * time.Second)
	for {
		if tcpOpen(localPort, 300*time.Millisecond) {
			return pf, nil
		}
		select {
		case <-pf.waitDone:
			cancel()
			return nil, fmt.Errorf("port-forward %s %d:%d exited: %w (%s)",
				target, localPort, remotePort, pf.waitErr, output.String())
		case <-time.After(200 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			pf.Stop()
			return nil, fmt.Errorf("port-forward %s %d:%d: local port not ready after 30 s (%s)",
				target, localPort, remotePort, output.String())
		}
	}
}

// Stop terminates the port-forward and waits for kubectl to exit.
func (p *PortForward) Stop() {
	if p == nil || p.cancel == nil {
		return
	}
	p.cancel()
	select {
	case <-p.waitDone:
	case <-time.After(5 * time.Second):
		if p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
		<-p.waitDone
	}
	p.cancel = nil
}

// FreePort reserves a port on the loopback interface and returns its number.
func FreePort() (int, error) {
	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("reserve port: %w", err)
	}
	addr, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		_ = listener.Close()
		return 0, fmt.Errorf("reserve port: unexpected address %T", listener.Addr())
	}
	port := addr.Port
	if err := listener.Close(); err != nil {
		return 0, fmt.Errorf("release port: %w", err)
	}
	return port, nil
}

func tcpOpen(port int, timeout time.Duration) bool {
	dialer := &net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(context.Background(), "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}
