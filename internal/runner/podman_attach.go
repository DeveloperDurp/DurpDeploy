package runner

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
	"syscall"
)

// Attach before start so even a short script has its complete output captured.
// The runtime receives scripts through stdin and never through its arguments.
func (p containerEndpoint) startAttached(
	ctx context.Context, name, input string, output io.Writer,
) error {
	path := "containers/" + name
	var conn net.Conn
	trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		conn = info.Conn
	}}
	request, err := http.NewRequestWithContext(
		httptrace.WithClientTrace(ctx, trace),
		http.MethodPost,
		"http://runtime/v5.0.0/libpod/"+path+
			"/attach?stream=true&stdout=true&stderr=true&stdin=true&detachKeys=",
		nil,
	)
	if err != nil {
		return err
	}
	request.Header.Set("Connection", "Upgrade")
	request.Header.Set("Upgrade", "tcp")
	response, err := p.podmanAPI.Do(request)
	if err != nil {
		return fmt.Errorf("attach Podman workload: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	stream, writable := response.Body.(io.Writer)
	socket, halfClose := conn.(*net.UnixConn)
	if response.StatusCode != http.StatusSwitchingProtocols || !writable ||
		!halfClose ||
		!strings.EqualFold(response.Header.Get("Upgrade"), "tcp") {
		return errors.New("cannot establish Podman workload stream")
	}
	stop := context.AfterFunc(ctx, func() { _ = socket.Close() })
	defer stop()
	if !p.podmanPost(ctx, path+"/start", nil) {
		return errors.Join(
			errors.New("cannot confirm Podman workload start"),
			ctx.Err(),
		)
	}
	sent := make(chan error, 1)
	go func() {
		_, writeErr := io.Copy(stream, strings.NewReader(input))
		sent <- errors.Join(writeErr, socket.CloseWrite())
	}()
	readErr := readPodmanOutput(response.Body, output, output)
	// EOF or a rejected log ends this exchange. Closing the socket also
	// releases a blocked input write if the workload exited early.
	_ = socket.Close()
	sendErr := <-sent
	if readErr == nil && ctx.Err() == nil &&
		(errors.Is(sendErr, net.ErrClosed) || errors.Is(sendErr, syscall.EPIPE)) {
		// An interpreter can exit before consuming its whole script.
		// The caller still requires the workload's real exit status.
		return nil
	}
	return errors.Join(readErr, sendErr, ctx.Err())
}

func readPodmanOutput(stream io.Reader, stdout, stderr io.Writer) error {
	var header [8]byte
	var buffer [32 * 1024]byte
	for {
		_, err := io.ReadFull(stream, header[:])
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if header[1] != 0 || header[2] != 0 || header[3] != 0 {
			return errors.New("invalid Podman output stream")
		}
		var output io.Writer
		switch header[0] {
		case 1:
			output = stdout
		case 2:
			output = stderr
		default:
			return errors.New("invalid Podman output stream")
		}
		length := int64(binary.BigEndian.Uint32(header[4:]))
		frame := io.LimitReader(stream, length)
		n, err := io.CopyBuffer(output, frame, buffer[:])
		if err != nil {
			return err
		}
		if n != length {
			return io.ErrUnexpectedEOF
		}
	}
}
