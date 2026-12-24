// dood gives each sandbox its own view of one Docker Engine.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"
)

func readConfig(path string) (*config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var c config
	if err := c.load(f, filepath.Ext(path) == ".json"); err != nil {
		return nil, err
	}
	return &c, nil
}

type policies struct{ atomic.Pointer[config] }

type daemon struct {
	active  policies
	engine  http.RoundTripper
	servers map[string]*http.Server
	failed  chan error
}

func listen(dir string) (net.Listener, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "docker.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

// Only the signal loop changes the servers. Requests read one immutable config.
func (d *daemon) apply(ctx context.Context, next *config) error {
	if old := d.active.Load(); old != nil && (next.Engine != old.Engine || next.Directory != old.Directory) {
		return fmt.Errorf("changes to engine or directory require a restart")
	}
	if err := next.resolve(ctx, d.engine); err != nil {
		return err
	}
	// Bind all new sockets before publishing any permission changes.
	added := map[string]net.Listener{}
	for name := range next.Sandboxes {
		if d.servers[name] != nil {
			continue
		}
		l, err := listen(filepath.Join(next.Directory, name))
		if err != nil {
			for _, pending := range added {
				pending.Close()
			}
			return err
		}
		added[name] = l
	}
	d.active.Store(next)
	for name, server := range d.servers {
		if _, ok := next.Sandboxes[name]; !ok {
			server.Close()
			delete(d.servers, name)
		}
	}
	for name, listener := range added {
		handler := &proxy{name: name, engine: d.engine, active: &d.active}
		server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
		d.servers[name] = server
		log.Printf("%s listening on %s", name, listener.Addr())
		go func() {
			if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
				select {
				case d.failed <- err:
				case <-ctx.Done():
				}
			}
		}()
	}
	return nil
}

func (d *daemon) close() {
	for _, server := range d.servers {
		server.Close()
	}
}

func run(path string) error {
	c, err := readConfig(path)
	if err != nil {
		return err
	}
	engine := c.Engine
	dialer := net.Dialer{Timeout: 5 * time.Second}
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dialer.DialContext(ctx, "unix", engine)
	}}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	d := daemon{engine: tr, servers: map[string]*http.Server{}, failed: make(chan error)}
	defer d.close()
	if err := d.apply(ctx, c); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-d.failed:
			return err
		case <-hup:
			next, err := readConfig(path)
			if err == nil {
				err = d.apply(ctx, next)
			}
			if err != nil {
				log.Printf("reload failed, keeping previous permissions: %v", err)
			} else {
				log.Print("configuration reloaded")
			}
		}
	}
}

func main() {
	if err := command(os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}
