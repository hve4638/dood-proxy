package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
)

const owner = "io.dood.sandbox"

var (
	version    = regexp.MustCompile(`^/v1\.([4-9][0-9]|[1-9][0-9]{2,})/`)
	missing    = errors.New("no such resource in this sandbox")
	denied     = errors.New("operation outside sandbox permissions")
	badRequest = errors.New("invalid request")
	upstream   = errors.New("engine lookup failed")
)

type proxy struct {
	name string
	sandbox
	engine http.RoundTripper
	active *policies
}

func (p *proxy) policy() sandbox {
	if p.active != nil {
		return p.active.Load().Sandboxes[p.name]
	}
	return p.sandbox
}

// Keep fields we don't change, including integer precision.
type object = map[string]any

func field(o object, k string) object { v, _ := o[k].(object); return v }
func str(o object, k string) string   { v, _ := o[k].(string); return v }
func decode(r io.Reader, v any) error {
	d := json.NewDecoder(r)
	d.UseNumber()
	return d.Decode(v)
}

func (p *proxy) get(ctx context.Context, endpoint string) (object, error) {
	return p.engineObject(ctx, "GET", endpoint, nil)
}

func (p *proxy) engineObject(ctx context.Context, method, endpoint string, body io.Reader) (object, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+endpoint, body)
	if err != nil {
		return nil, badRequest
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := p.engine.RoundTrip(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", upstream, err)
	}
	defer res.Body.Close()
	if res.StatusCode == 404 {
		return nil, missing
	}
	if res.StatusCode != 200 && res.StatusCode != 201 {
		return nil, fmt.Errorf("%w: HTTP %d", upstream, res.StatusCode)
	}
	var o object
	if err := decode(res.Body, &o); err != nil || o == nil {
		return nil, upstream
	}
	return o, nil
}

func (p *proxy) prefix() string          { return "dood-" + p.name + "__" }
func (p *proxy) logical(s string) string { return strings.TrimPrefix(s, p.prefix()) }

// The value receiver keeps one permission snapshot for the entire request.
func (p proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.sandbox = p.policy()
	r.URL.RawPath = ""
	route := version.ReplaceAllString(r.URL.Path, "/")
	reverse := httputil.ReverseProxy{
		Transport: p.engine,
		Rewrite: func(req *httputil.ProxyRequest) {
			req.Out.URL.Scheme = "http"
			req.Out.URL.Host = "docker"
			req.Out.Host = "docker"
		},
	}
	err := p.route(r, route, &reverse)
	if err == nil {
		reverse.ServeHTTP(w, r)
		return
	}
	status := http.StatusForbidden
	switch {
	case errors.Is(err, badRequest):
		status = http.StatusBadRequest
	case errors.Is(err, upstream):
		status = http.StatusBadGateway
	case errors.Is(err, missing):
		status = http.StatusNotFound
	}
	log.Printf("%s %s %q: %q", p.name, r.Method, route, err.Error())
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(object{"message": "dood: " + err.Error()})
}

// Explicit API surface. Unknown operations (including all daemon-wide prunes) stop here.
func (p *proxy) route(r *http.Request, route string, rp *httputil.ReverseProxy) error {
	if path.Clean(r.URL.Path) != r.URL.Path || path.Clean(route) != route {
		return badRequest
	}
	upgrade := strings.EqualFold(r.Header.Get("Upgrade"), "tcp")
	h2c := strings.EqualFold(r.Header.Get("Upgrade"), "h2c")
	r.Header.Del("Upgrade")
	method := r.Method
	switch method + " " + route {
	case "HEAD /_ping", "GET /_ping", "GET /version":
		return nil
	case "POST /grpc", "POST /session":
		if !h2c || !p.image("build") {
			return denied
		}
		r.Header.Set("Upgrade", "h2c")
		if route == "/grpc" {
			p.filterBuild(r, rp)
		}
		return nil
	}
	if route == r.URL.Path {
		return fmt.Errorf("%w: Docker API v1.40 or newer required", badRequest)
	}
	switch method + " " + route {
	case "GET /info":
		if !p.image("build") {
			return denied
		}
		rp.ModifyResponse = buildInfo
		return nil
	case "POST /images/create":
		// Docker also uses this route for image imports. Allow only pulls.
		q := r.URL.Query()
		if !p.image("pull") || q.Get("fromImage") == "" || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			return denied
		}
		for k := range q {
			if (k != "fromImage" && k != "tag" && k != "platform") || len(q[k]) != 1 {
				return denied
			}
		}
		r.URL.RawQuery = q.Encode()
		return nil
	case "GET /containers/json", "GET /networks", "GET /volumes":
		kind := map[string]string{"/containers/json": "container", "/networks": "network", "/volumes": "volume"}[route]
		// Let Docker filter before applying limits such as docker ps -l.
		q := r.URL.Query()
		filters := map[string][]string{}
		// Compose looks up external networks by name. They have no owner label.
		onlyOwned := kind != "network" || len(p.Networks) == 0
		raw := q.Get("filters")
		if onlyOwned && (raw == "" || json.Unmarshal([]byte(raw), &filters) == nil && filters != nil) {
			filters["label"] = append(filters["label"], owner+"="+p.name)
			data, _ := json.Marshal(filters)
			q.Set("filters", string(data))
			r.URL.RawQuery = q.Encode()
		}
		// Also enforce ownership on the response, including legacy filter formats.
		rp.ModifyResponse = func(res *http.Response) error { return p.list(res, kind) }
		return nil
	case "POST /containers/create":
		return p.create(r)
	case "POST /networks/create":
		return edit(r, p.createNetwork)
	case "POST /volumes/create":
		rp.ModifyResponse = p.inspect("", "")
		return edit(r, p.createVolume)
	}
	if method == "GET" && route != "/images/json" && strings.HasPrefix(route, "/images/") && strings.HasSuffix(route, "/json") {
		if !p.image("inspect") {
			return denied
		}
		return nil
	}
	parts := strings.Split(strings.TrimPrefix(route, "/"), "/")
	if len(parts) < 2 || len(parts) > 3 {
		return denied
	}
	kind, ref := parts[0], parts[1]
	if !resource.MatchString(ref) {
		return badRequest
	}
	op := ""
	if len(parts) == 3 {
		op = parts[2]
	}
	setID := func(id string) {
		r.URL.Path = strings.TrimSuffix(r.URL.Path, route) + "/" + kind + "/" + id
		if op != "" {
			r.URL.Path += "/" + op
		}
	}
	switch kind {
	case "networks", "volumes":
		if kind == "networks" && method == "POST" && op == "connect" {
			net, err := p.network(r.Context(), ref, "network.connect")
			if err != nil {
				return err
			}
			setID(str(net, "Id"))
			return edit(r, func(o object) error {
				if err := keep(o, "Container", "EndpointConfig"); err != nil {
					return err
				}
				if err := keep(field(o, "EndpointConfig"), "Aliases"); err != nil {
					return err
				}
				id, _, err := p.container(r.Context(), str(o, "Container"), "connect")
				o["Container"] = id
				return err
			})
		}
		if op != "" || (method != "GET" && method != "DELETE") {
			return denied
		}
		action := "inspect"
		if method == "DELETE" {
			action = "remove"
		}
		if kind == "volumes" {
			v, err := p.volume(r.Context(), ref, "volume."+action)
			if err != nil {
				return err
			}
			setID(str(v, "Name"))
		} else {
			net, err := p.network(r.Context(), ref, "network."+action)
			if err != nil {
				return err
			}
			setID(str(net, "Id"))
			if p.external(net) {
				rp.ModifyResponse = func(res *http.Response) error {
					if res.StatusCode != http.StatusOK {
						return nil
					}
					defer res.Body.Close()
					return replace(res, networkSummary(net))
				}
				return nil
			}
		}
		if method == "GET" {
			rp.ModifyResponse = p.inspect("", "")
		}
		return nil
	case "exec":
		if !fullID.MatchString(ref) || !slices.Contains([]string{"GET json", "POST start", "POST resize"}, method+" "+op) {
			return denied
		}
		ex, err := p.get(r.Context(), "/exec/"+ref+"/json")
		if err != nil {
			return err
		}
		id := str(ex, "ContainerID")
		if !fullID.MatchString(id) {
			return denied
		}
		allowed, _, err := p.container(r.Context(), id, "exec")
		if err != nil {
			return err
		}
		if id != allowed {
			return denied
		}
		if op == "start" && upgrade {
			r.Header.Set("Upgrade", "tcp")
		}
		return nil
	case "containers":
		switch method + " " + op {
		case "GET json", "GET logs", "POST exec", "POST start", "POST stop", "POST restart", "POST wait", "POST attach", "POST resize", "POST kill", "POST rename", "DELETE ":
			if op != "exec" && (r.ContentLength != 0 || len(r.TransferEncoding) != 0) {
				return fmt.Errorf("%w: unexpected container operation body", badRequest)
			}
		default:
			return denied
		}
		id, alias, err := p.container(r.Context(), ref, op)
		if err != nil {
			return err
		}
		setID(id)
		switch op {
		case "rename":
			q := r.URL.Query()
			name := q.Get("name")
			if len(q["name"]) != 1 || !resource.MatchString(name) {
				return badRequest
			}
			if _, reserved := p.Grants[name]; reserved {
				return denied
			}
			if !slices.Contains(p.Manage, name) {
				q.Set("name", p.prefix()+name)
			}
			r.URL.RawQuery = q.Encode()
		case "": // DELETE
			if alias != "" {
				for _, v := range r.URL.Query()["v"] {
					if v != "0" && v != "false" {
						return fmt.Errorf("cannot remove volumes of a host container")
					}
				}
			}
		case "json":
			rp.ModifyResponse = p.inspect(alias, id)
		case "attach":
			if upgrade {
				r.Header.Set("Upgrade", "tcp")
			}
		case "exec":
			return edit(r, func(o object) error {
				if err := exactKeys(o, "Privileged"); err != nil {
					return err
				}
				if o["Privileged"] == true {
					return denied
				}
				return nil
			})
		}
		return nil
	}
	return denied
}

func (p *proxy) container(ctx context.Context, ref, op string) (id, grantAlias string, err error) {
	for alias, g := range p.Grants {
		if ref == alias || ref == g.ID {
			// Docker CLI performs inspect before logs and exec.
			if op == "json" || slices.Contains(g.Allow, op) {
				return g.ID, alias, nil
			}
			return "", "", denied
		}
	}
	action := op
	switch op {
	case "json":
		action = "inspect"
	case "":
		action = "remove"
	}
	allowed := p.allows("container." + action)
	var o object
	// Docker run and exec use the full ID after the initial request by name.
	if slices.Contains(p.Manage, ref) || len(p.Manage) > 0 && fullID.MatchString(ref) {
		o, err = p.get(ctx, "/containers/"+ref+"/json")
	} else if allowed || len(p.Manage) > 0 {
		o, err = p.lookup(ctx, "containers", ref, "/json")
	} else {
		return "", "", denied
	}
	if err != nil {
		return "", "", err
	}
	id = str(o, "Id")
	if !fullID.MatchString(id) {
		return "", "", upstream
	}
	name := strings.TrimPrefix(str(o, "Name"), "/")
	managed := op != "rename" && (ref == name || ref == id) && slices.Contains(p.Manage, name)
	labels := field(field(o, "Config"), "Labels")
	label := str(labels, owner)
	if managed && label == "" {
		// A host-created service keeps its own mounts and a reduced inspect response.
		if op == "json" || op == "" || slices.Contains(serviceActions, op) {
			return id, name, nil
		}
		return "", "", denied
	}
	if !managed && !allowed && !p.inProject(labels) {
		return "", "", denied
	}
	if label != p.name {
		return "", "", missing
	}
	if op == "start" || op == "restart" {
		if err := p.recheckMounts(ctx, o); err != nil {
			return "", "", err
		}
	}
	return id, "", nil
}

func (p *proxy) external(net object) bool {
	return slices.Contains(p.Networks, str(net, "Name")) && str(field(net, "Labels"), owner) == ""
}

// Do not expose peers, labels, or driver options on a shared network.
func networkSummary(net object) object {
	return object{"Name": net["Name"], "Id": net["Id"], "Driver": net["Driver"], "Scope": net["Scope"]}
}

func (p *proxy) network(ctx context.Context, ref, action string) (object, error) {
	sharedName := slices.Contains(p.Networks, ref)
	byID := len(p.Networks) > 0 && fullID.MatchString(ref)
	if !sharedName && !byID && !p.allows(action) && len(p.Manage) == 0 {
		return nil, denied
	}
	o, err := p.lookup(ctx, "networks", ref, "")
	if err != nil {
		return nil, err
	}
	if p.external(o) && (str(o, "Name") == ref || str(o, "Id") == ref) {
		if action == "network.inspect" || action == "network.connect" {
			return o, nil
		}
		return nil, denied
	}
	if sharedName || action == "network.connect" {
		return nil, denied
	}
	labels := field(o, "Labels")
	if str(labels, owner) != p.name || !p.allows(action) && !p.inProject(labels) {
		return nil, missing
	}
	return o, nil
}

func (p *proxy) lookup(ctx context.Context, kind, ref, suffix string) (object, error) {
	if !resource.MatchString(ref) {
		return nil, badRequest
	}
	get := func(name string) (object, error) { return p.get(ctx, "/"+kind+"/"+name+suffix) }
	name := p.prefix() + ref
	if kind == "networks" && (slices.Contains(p.Networks, ref) || fullID.MatchString(ref)) {
		name = ref
	}
	o, err := get(name)
	// Docker also assigns unprefixed random names for unnamed containers.
	// Both lookups require the same owner label check by the caller.
	if name != ref && errors.Is(err, missing) {
		o, err = get(ref)
	}
	if err == nil && !fullID.MatchString(str(o, "Id")) {
		return nil, upstream
	}
	return o, err
}

func edit(r *http.Request, fn func(object) error) error {
	var body object
	defer r.Body.Close()
	const limit = 4 << 20
	input, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil || len(input) > limit || !json.Valid(input) || decode(bytes.NewReader(input), &body) != nil || body == nil {
		return fmt.Errorf("%w: expected one JSON object (max 4 MiB)", badRequest)
	}
	if err := fn(body); err != nil {
		return err
	}
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	r.ContentLength = int64(len(data))
	r.TransferEncoding = nil
	return nil
}

func replace(res *http.Response, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	res.Body = io.NopCloser(bytes.NewReader(data))
	res.ContentLength = int64(len(data))
	res.Header.Del("Content-Length")
	return nil
}

func (p *proxy) list(res *http.Response, kind string) error {
	if res.StatusCode != 200 {
		return nil
	}
	defer res.Body.Close()
	var items []object
	if kind == "volume" {
		var result struct{ Volumes []object }
		if err := decode(res.Body, &result); err != nil {
			return err
		}
		items = result.Volumes
	} else if err := decode(res.Body, &items); err != nil {
		return err
	}
	out := []object{}
	for _, o := range items {
		if kind == "network" && p.external(o) {
			out = append(out, networkSummary(o))
			continue
		}
		if str(field(o, "Labels"), owner) != p.name {
			continue
		}
		if !p.allows(kind+".list") && !p.inProject(field(o, "Labels")) {
			names, _ := o["Names"].([]any)
			if kind != "container" || len(names) != 1 || !slices.Contains(p.Manage, strings.TrimPrefix(fmt.Sprint(names[0]), "/")) {
				continue
			}
		}
		p.rename(o)
		out = append(out, o)
	}
	if kind == "volume" {
		return replace(res, object{"Volumes": out})
	}
	return replace(res, out)
}

func (p *proxy) inspect(alias, id string) func(*http.Response) error {
	return func(res *http.Response) error {
		if res.StatusCode != 200 && res.StatusCode != 201 {
			if alias != "" {
				defer res.Body.Close()
				return replace(res, object{"message": "dood: cannot inspect delegated service"})
			}
			return nil
		}
		defer res.Body.Close()
		var o object
		if err := decode(res.Body, &o); err != nil {
			return err
		}
		if alias != "" {
			if str(o, "Id") != id {
				return upstream
			}
			// CLI preflight only. Don't expose the service's env or mounts.
			state := field(o, "State")
			o = object{
				"Id": id, "Name": "/" + alias,
				"State":  object{"Running": state["Running"], "Paused": state["Paused"], "Restarting": state["Restarting"], "Status": state["Status"]},
				"Config": object{"Tty": field(o, "Config")["Tty"]},
			}
		} else {
			p.rename(o)
		}
		return replace(res, o)
	}
}

func (p *proxy) rename(o object) {
	if mounts, ok := o["Mounts"].([]any); ok {
		for _, v := range mounts {
			if m, ok := v.(object); ok && str(m, "Type") == "volume" {
				m["Name"] = p.logical(str(m, "Name"))
			}
		}
	}
	if name := str(o, "Name"); name != "" {
		if base, ok := strings.CutPrefix(name, "/"); ok {
			o["Name"] = "/" + p.logical(base)
		} else {
			o["Name"] = p.logical(name)
		}
	}
	if names, ok := o["Names"].([]any); ok {
		for i, n := range names {
			names[i] = "/" + p.logical(strings.TrimPrefix(fmt.Sprint(n), "/"))
		}
	}
	settings := field(o, "NetworkSettings")
	if nets := field(settings, "Networks"); nets != nil {
		renamed := object{}
		for name, v := range nets {
			renamed[p.logical(name)] = v
		}
		settings["Networks"] = renamed
	}
	for _, v := range field(o, "Containers") {
		if c, ok := v.(object); ok {
			c["Name"] = p.logical(str(c, "Name"))
		}
	}
}
