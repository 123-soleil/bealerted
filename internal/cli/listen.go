package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/bealerted/bealerted/internal/config"
)

// listen opens the TCP address and the Unix socket of the API. Either can be empty.
func listen(ctx context.Context, s config.Settings) ([]net.Listener, error) {
	var listeners []net.Listener
	if *s.Listen != "" {
		l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", *s.Listen)
		if err != nil {
			return nil, err
		}
		listeners = append(listeners, l)
	}
	if s.Socket != "" {
		l, err := listenSocket(ctx, s.Socket, s.SocketMode)
		if err != nil {
			closeAll(listeners)
			return nil, fmt.Errorf("socket %s: %w", s.Socket, err)
		}
		listeners = append(listeners, l)
	}
	return listeners, nil
}

func closeAll(listeners []net.Listener) {
	for _, l := range listeners {
		_ = l.Close()
	}
}

// listenSocket opens a Unix socket. Closing it removes its file.
func listenSocket(ctx context.Context, path string, mode fs.FileMode) (net.Listener, error) {
	// An absolute path is always a file: Linux has other sockets, that no permission protects.
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := removeStale(ctx, path); err != nil {
		return nil, err
	}
	l, err := (&net.ListenConfig{}).Listen(ctx, "unix", path)
	if errors.Is(err, syscall.EINVAL) {
		return nil, errors.New("this path is too long for a socket, the limit is about 100 characters")
	}
	if err != nil {
		return nil, errors.Unwrap(err) // Without the path, which is already in the error.
	}
	if err := os.Chmod(path, mode); err != nil {
		_ = l.Close()
		return nil, err
	}
	return l, nil
}

// removeStale removes the socket that a crash left. It never removes another kind of file,
// nor the socket of a program that runs.
func removeStale(ctx context.Context, path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode().Type() != fs.ModeSocket {
		return errors.New("this file exists and is not a socket")
	}
	c, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "unix", path)
	switch {
	case err == nil:
		_ = c.Close()
		return errors.New("another program uses it")
	case errors.Is(err, syscall.ECONNREFUSED):
		return os.Remove(path)
	}
	return errors.Unwrap(err) // For example, it belongs to another user.
}
