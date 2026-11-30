package sandbox

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"
)

// waitReady blocks until rc succeeds, ctx is cancelled, or rc.Timeout elapses.
//
// Docker Desktop on macOS does NOT expose bridge network IPs to the host
// (verified by probe). So we exec a check command INSIDE the container itself:
//
//   tcp:  nc -z 127.0.0.1 <port>  (busybox nc, present in most minimal images)
//   http: wget -q -O - http://127.0.0.1:<port><path>  (busybox wget)
//
// Images that have neither (e.g. distroless) must either expose a healthcheck
// route or publish a port; we recommend the former.
func (s *Sandbox) waitReady(ctx context.Context, c *Container, rc ReadinessCheck) error {
	if rc.Timeout == 0 {
		rc.Timeout = 30 * time.Second
	}
	if rc.Interval == 0 {
		rc.Interval = 250 * time.Millisecond
	}
	if rc.Port == 0 {
		return fmt.Errorf("readiness: port required for mode %q", rc.Mode)
	}
	deadline := time.Now().Add(rc.Timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var err error
		switch rc.Mode {
		case "host_tcp":
			// Dial 127.0.0.1:port from the host (requires -p publish).
			d := net.Dialer{Timeout: 500 * time.Millisecond}
			conn, derr := d.DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", rc.Port))
			if derr == nil {
				conn.Close()
				return nil
			}
			err = derr
		case "tcp":
			probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			_, err = s.Exec(probeCtx, c, []string{"nc", "-z", "127.0.0.1", fmt.Sprintf("%d", rc.Port)})
			cancel()
			if err == nil {
				return nil
			}
		case "http":
			path := rc.HTTPPath
			if path == "" {
				path = "/"
			}
			if !strings.HasPrefix(path, "/") {
				path = "/" + path
			}
			url := fmt.Sprintf("http://127.0.0.1:%d%s", rc.Port, path)
			// busybox wget returns 0 only on 2xx; -q quiet, -T 1 timeout, -t 1 tries.
			probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			_, err = s.Exec(probeCtx, c, []string{"wget", "-q", "-T", "1", "-t", "1", "-O", "/dev/null", url})
			cancel()
			if err == nil {
				return nil
			}
		default:
			return fmt.Errorf("readiness: unknown mode %q", rc.Mode)
		}
		lastErr = err
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(rc.Interval):
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("timeout")
	}
	return fmt.Errorf("readiness %s %s failed after %s: %w", rc.Mode, c.Name, rc.Timeout, lastErr)
}
