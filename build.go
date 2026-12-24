package main

import (
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/http/httputil"

	"golang.org/x/net/http2"
)

// Buildx upgrades /grpc to a multiplexed BuildKit connection. Filter each
// RPC so a build permission does not also grant access to cache pruning.
func (p *proxy) filterBuild(r *http.Request, rp *httputil.ReverseProxy) {
	var engine net.Conn
	trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { engine = info.Conn }}
	*r = *r.WithContext(httptrace.WithClientTrace(r.Context(), trace))
	rp.ModifyResponse = func(res *http.Response) error {
		if res.StatusCode != http.StatusSwitchingProtocols {
			return nil
		}
		if engine == nil {
			return upstream
		}
		// Read through Body to preserve bytes buffered during the upgrade.
		cc, err := (&http2.Transport{}).NewClientConn(&buildConn{engine, res.Body})
		if err != nil {
			return err
		}
		front, back := net.Pipe()
		res.Body = front
		go p.serveBuild(back, cc)
		return nil
	}
}

func (p *proxy) serveBuild(conn net.Conn, cc *http2.ClientConn) {
	defer conn.Close()
	defer cc.Close()
	proxy := &httputil.ReverseProxy{Transport: cc, Rewrite: func(pr *httputil.ProxyRequest) {
		pr.Out.URL.Scheme = "http"
		pr.Out.URL.Host = "docker"
	}}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// One upgraded connection can carry new builds after a reload.
		s := p.policy()
		if !s.image("build") || r.Method != "POST" || !buildRPC(r.URL.Path) {
			w.Header().Set("Content-Type", "application/grpc")
			w.Header().Set("Grpc-Status", "7") // PermissionDenied
			w.Header().Set("Grpc-Message", "dood: unsupported BuildKit operation")
			return
		}
		proxy.ServeHTTP(w, r)
	})
	(&http2.Server{}).ServeConn(conn, &http2.ServeConnOpts{Handler: handler})
}

type buildConn struct {
	net.Conn
	buffered io.Reader
}

func (c *buildConn) Read(b []byte) (int, error) { return c.buffered.Read(b) }

func buildRPC(path string) bool {
	switch path {
	case "/moby.buildkit.v1.Control/Info", "/moby.buildkit.v1.Control/ListWorkers",
		"/moby.buildkit.v1.Control/Solve", "/moby.buildkit.v1.Control/Status",
		"/moby.buildkit.v1.frontend.LLBBridge/Ping", "/moby.buildkit.v1.frontend.LLBBridge/Solve",
		"/moby.buildkit.v1.frontend.LLBBridge/Return":
		return true
	}
	return false
}

// Buildx checks the driver and platform. Do not expose the full host inventory.
func buildInfo(res *http.Response) error {
	if res.StatusCode != 200 {
		return nil
	}
	defer res.Body.Close()
	var o object
	if err := decode(res.Body, &o); err != nil {
		return err
	}
	info := object{}
	for _, k := range []string{"Driver", "OSType", "Architecture", "ServerVersion"} {
		info[k] = o[k]
	}
	return replace(res, info)
}
