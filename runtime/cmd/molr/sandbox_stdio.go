package main

import (
	"context"
	"fmt"
	"io"
	"molr.ai/runtime/internal/installrecord"
	"net"
	"net/url"
	"os"
	"path/filepath"

	"molr.ai/runtime/internal/config"
)

func installedSandboxConfig() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	record, err := installrecord.Read(filepath.Join(filepath.Dir(filepath.Dir(exe)), "installation.json"))
	if err != nil {
		return "", err
	}
	if record.Mode != "sandbox" || record.State != "installed" {
		return "", fmt.Errorf("installed sandbox required")
	}
	return filepath.Join(record.Paths.Config, "server.json"), nil
}

// relaySandbox carries one TLS connection. Only the node's configured local
// service is reachable; stdin never selects the network or destination.
func relaySandbox(ctx context.Context, cfg config.Config, input io.Reader, output io.Writer) error {
	origin, err := url.Parse(cfg.HTTP.PublicURL)
	if err != nil || origin.Scheme != "https" || cfg.HTTP.TLSMode != "direct" {
		return fmt.Errorf("sandbox relay requires direct TLS")
	}
	_, port, err := net.SplitHostPort(cfg.HTTP.Listen)
	if err != nil || port == "0" || port == "" {
		return fmt.Errorf("invalid sandbox listener")
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp4", net.JoinHostPort("127.0.0.1", port))
	if err != nil {
		return err
	}
	defer conn.Close()
	if closer, ok := input.(io.Closer); ok {
		defer closer.Close()
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	go func() {
		_, e := io.Copy(conn, input)
		if e != nil {
			conn.Close()
			return
		}
		conn.(*net.TCPConn).CloseWrite()
	}()
	_, err = io.Copy(output, conn)
	return err
}
