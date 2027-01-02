package agentserver

import (
	"context"
	"errors"
	"io"
	"net"
)

// Keep the socket and its admission reservation until both FINs have drained.
// A scheduler close or tunnel shutdown must also interrupt a blocked TCP Read.
func PipeEdgeTCP(ctx context.Context, ws *EdgeWSSession, id uint32, conn net.Conn) {
	stream, status := ws.Sched.Lookup(id)
	if status != edgeIDLive {
		return
	}
	defer ws.Sched.LocalClose(id, EdgeCloseNormal, "")
	finished := make(chan struct{})
	defer close(finished)
	go func() {
		select {
		case <-stream.done:
		case <-ws.Closed:
		case <-ctx.Done():
		case <-finished:
			return
		}
		_ = conn.Close()
	}()
	buf := make([]byte, edgeFramePayloadBytes())
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			if waitErr := ws.Sched.WaitEnqueue(ctx, id, buf[:n]); waitErr != nil {
				_ = ws.Sched.LocalClose(id, EdgeCloseUpstreamFailure, waitErr.Error())
				return
			}
		}
		if errors.Is(err, io.EOF) {
			if err := ws.Sched.LocalShutdown(id); err == nil {
				select {
				case <-stream.done:
				case <-ws.Closed:
				case <-ctx.Done():
				}
			}
			return
		}
		if err != nil {
			_ = ws.Sched.LocalClose(id, EdgeCloseUpstreamFailure, err.Error())
			return
		}
	}
}

func CloseWrite(conn net.Conn) {
	type closer interface{ CloseWrite() error }
	if cw, ok := conn.(closer); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = conn.Close()
}
