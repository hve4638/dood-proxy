// dood gives each sandbox its own view of one Docker Engine.
package main

import (
	"context"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

func run(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var c config
	if err := c.load(f, filepath.Ext(path) == ".json"); err != nil {
		return err
	}
	dialer := net.Dialer{Timeout: 5 * time.Second}
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dialer.DialContext(ctx, "unix", c.Engine)
	}}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := c.resolve(ctx, tr); err != nil {
		return err
	}
	failed := make(chan error, len(c.Sandboxes))
	for name, s := range c.Sandboxes {
		// Bind the directory, so a restarted proxy can replace the socket.
		dir := filepath.Join(c.Directory, name)
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		path := filepath.Join(dir, "docker.sock")
		listener, err := net.Listen("unix", path)
		if err != nil {
			return err
		}
		defer listener.Close()
		if err := os.Chmod(path, 0600); err != nil {
			return err
		}
		log.Printf("%s listening on %s", name, path)
		server := http.Server{Handler: &proxy{name, s, tr}, ReadHeaderTimeout: 10 * time.Second}
		go func() { failed <- server.Serve(listener) }()
	}
	select {
	case <-ctx.Done():
		return nil
	case err := <-failed:
		return err
	}
}

func main() {
	flag.Parse()
	if flag.NArg() != 1 {
		log.Fatal("usage: dood CONFIG.yaml (or legacy CONFIG.json)")
	}
	if err := run(flag.Arg(0)); err != nil {
		log.Fatal(err)
	}
}
