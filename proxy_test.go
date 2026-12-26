package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeEngine func(*http.Request) *http.Response

func (fn fakeEngine) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r), nil }

func reply(status int, o any) *http.Response {
	data, _ := json.Marshal(o)
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(data)))}
}

func request(t *testing.T, p *proxy, method, path, body string, want int) string {
	t.Helper()
	w := httptest.NewRecorder()
	p.ServeHTTP(w, httptest.NewRequest(method, "/v1.54"+path, strings.NewReader(body)))
	if w.Code != want {
		t.Fatalf("%s %s: got %d %s, want %d", method, path, w.Code, w.Body, want)
	}
	return w.Body.String()
}

func TestNoForward(t *testing.T) {
	p := &proxy{name: "a", sandbox: sandbox{Create: true}, engine: fakeEngine(func(r *http.Request) *http.Response { t.Fatalf("unexpected %s %s", r.Method, r.URL); return nil })}
	for _, s := range []string{"containers", "images", "networks", "volumes", "build"} {
		request(t, p, "POST", "/"+s+"/prune", "", 403)
	}
	for _, h := range []string{
		`"Privileged":true`, `"PidMode":"host"`, `"Devices":[{}]`, `"NetworkMode":"host"`, `"CapAdd":["SYS_ADMIN"]`,
		`"Binds":["/host:/app"]`, `"VolumesFrom":["service"]`, `"Mounts":[{"Type":"volume"}]`,
		`"MaskedPaths":[]`, `"ReadonlyPaths":[]`, `"CgroupParent":"other"`, `"Runtime":"other"`,
		`"Annotations":{"key":"value"}`, `"LogConfig":{"Type":"custom"}`, `"RestartPolicy":{"Name":"always"}`,
		`"OomScoreAdj":10`, `"UnknownSetting":true`, `"IpcMode":"shareable"`,
	} {
		request(t, p, "POST", "/containers/create", `{"HostConfig":{`+h+`}}`, 403)
	}
	p.Grants = map[string]grant{"svc": {strings.Repeat("e", 64), []string{"exec"}}}
	request(t, p, "POST", "/containers/svc/exec", `{"Privileged":true}`, 403)
	request(t, p, "POST", "/volumes/create", "{}", 403)
	request(t, p, "POST", "/networks/create", `{"Name":"net","Driver":"macvlan"}`, 403)
	request(t, p, "POST", "/networks/create", `{"Name":"net","IPAM":{"Config":[{}]}}`, 403)
	request(t, p, "POST", "/containers/create", `{"NetworkingConfig":{"EndpointsConfig":{"default":{"Links":["other"]}}}}`, 403)
	request(t, p, "POST", "/containers/create", `{"NetworkingConfig":{"EndpointsConfig":{"default":{"IPAMConfig":{"IPv4Address":"example"}}}}}`, 403)
	request(t, p, "POST", "/containers/create", `{"NetworkingConfig":{"EndpointsConfig":{"bad?name":{}}}}`, 400)
	for _, op := range []string{"start", "stop", "restart", "kill"} {
		request(t, p, "POST", "/containers/db/"+op, "{}", 400)
	}
	for _, prefix := range []string{"", "/v1.39", "/v1.20"} {
		w := httptest.NewRecorder()
		p.ServeHTTP(w, httptest.NewRequest("POST", prefix+"/containers/db/start", nil))
		if w.Code != 400 {
			t.Fatal(w.Code)
		}
	}
}

func TestMounts(t *testing.T) {
	work, ro := t.TempDir(), t.TempDir()
	deep := filepath.Join(work, "src", "a", "b")
	if err := os.MkdirAll(deep, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ro, "file"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("src", filepath.Join(work, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing", filepath.Join(work, "broken")); err != nil {
		t.Fatal(err)
	}
	p := &proxy{name: "a", sandbox: sandbox{Create: true, Parent: "parent", Share: []string{"/work", "/ro"}}}
	inspects := 0
	p.engine = fakeEngine(func(r *http.Request) *http.Response {
		if r.Method == "GET" && r.URL.Path == "/volumes/dood-a__named" {
			return reply(200, object{"Name": "dood-a__named", "Driver": "local", "Labels": object{owner: "a"}, "Options": object{"type": "none"}})
		}
		if r.Method != "GET" || r.URL.Path != "/containers/parent/json" {
			t.Fatalf("unexpected %s %s", r.Method, r.URL)
		}
		inspects++
		return reply(200, object{"Mounts": []object{
			{"Type": "bind", "Source": work, "Destination": "/work", "RW": true},
			{"Type": "bind", "Source": ro, "Destination": "/ro", "RW": false},
			{"Type": "bind", "Source": "/secret", "Destination": "/work/private", "RW": true},
		}})
	})
	for _, src := range []string{"/work", "/work/private/file", "/work-old", "/work/../tmp", "/ro", "named", "/var/run/docker.sock",
		"/work/link", "/work/link/a/b", "/work/broken", "/work/missing"} {
		request(t, p, "POST", "/containers/create", `{"HostConfig":{"Binds":["`+src+`:/app"]}}`, 403)
	}
	request(t, p, "POST", "/containers/create", `{"HostConfig":{"Mounts":[{"Type":"volume","Source":"named"}]}}`, 403)
	inspects = 0
	h := object{"Binds": []any{"/work/src/a/b:/app"}, "Mounts": []any{object{"Source": "/ro/file", "Type": "bind", "ReadOnly": true}}}
	if err := p.mounts(t.Context(), h, nil); err != nil {
		t.Fatal(err)
	}
	if inspects != 1 {
		t.Fatalf("expected one parent inspect for both mounts, got %d", inspects)
	}
	if h["Binds"].([]any)[0] != deep+":/app" || h["Mounts"].([]any)[0].(object)["Source"] != filepath.Join(ro, "file") {
		t.Fatal(h)
	}
}

func TestOwnership(t *testing.T) {
	foreign := strings.Repeat("f", 64)
	session := strings.Repeat("c", 64)
	id := strings.Repeat("a", 64)
	p := &proxy{name: "a", sandbox: sandbox{Create: true, Grants: map[string]grant{"svc": {foreign, []string{"logs"}}}}}
	p.engine = fakeEngine(func(r *http.Request) *http.Response {
		switch r.Method + " " + r.URL.Path {
		case "GET /containers/dood-a__db/json":
			return reply(200, object{"Id": id, "Config": object{"Labels": object{owner: "a"}}})
		case "GET /containers/dood-a__other/json":
			return reply(200, object{"Id": foreign, "Config": object{"Labels": object{owner: "b"}}})
		case "GET /exec/" + session + "/json":
			return reply(200, object{"ContainerID": foreign})
		case "POST /v1.54/containers/" + id + "/stop", "GET /v1.54/containers/" + foreign + "/logs":
			return reply(200, "ok")
		case "GET /v1.54/containers/json":
			return reply(200, []object{{"Names": []string{"/dood-a__db"}, "Labels": object{owner: "a"}}, {"Names": []string{"/other"}, "Labels": object{owner: "b"}}})
		default:
			t.Fatalf("unexpected %s %s", r.Method, r.URL)
			return nil
		}
	})
	request(t, p, "POST", "/containers/db/stop", "", 200)
	request(t, p, "DELETE", "/containers/other", "", 404)
	request(t, p, "DELETE", "/containers/svc", "", 403)
	request(t, p, "GET", "/containers/svc/logs", "", 200)
	request(t, p, "POST", "/exec/"+session+"/start", "{}", 403)
	body := request(t, p, "GET", "/containers/json", "", 200)
	if strings.Contains(body, "other") || !strings.Contains(body, `"/db"`) {
		t.Fatal(body)
	}
}

func TestStrictFields(t *testing.T) {
	p := &proxy{name: "a", sandbox: sandbox{Create: true, Parent: "sandbox", Share: []string{"/work"}, Grants: map[string]grant{"svc": {strings.Repeat("a", 64), []string{"exec"}}}}}
	p.engine = fakeEngine(func(r *http.Request) *http.Response {
		if r.Method != "GET" || r.URL.Path != "/containers/sandbox/json" {
			t.Fatalf("unexpected %s %s", r.Method, r.URL)
		}
		return reply(200, object{"Mounts": []object{{"Type": "bind", "Source": "/project", "Destination": "/work", "RW": true}}})
	})
	for _, body := range []string{
		`{"hostconfig":{}}`, `{"Labels":{},"labels":{}}`, `{"HostConfig":{"bInds":[]}}`,
		`{"HostConfig":{"privileged":false}}`, `{"NetworkingConfig":{"endpointsConfig":{}}}`,
		`{"HostConfig":{"Mounts":[{"Type":"bind","Source":"/work","source":"/work"}]}}`,
		`{"HostConfig":{"Mounts":[{"Type":"bind","Source":"/work","BindOptions":{"propagation":""}}]}}`,
		`{"HostConfig":{"ſecurityOpt":[]}}`, `{} {}`, `{`,
	} {
		request(t, p, "POST", "/containers/create", body, 400)
	}
	request(t, p, "POST", "/containers/svc/exec", `{"privileged":false}`, 400)
	request(t, p, "POST", "/networks/create", `{"Name":"test","driver":"bridge"}`, 400)
	request(t, p, "POST", "/networks/create", `{"Name":"test","labels":{}}`, 400)
	for _, name := range []string{"db%3Ftest", "db%23test", "db%252Ftest", "db%0Atest"} {
		request(t, p, "GET", "/containers/"+name+"/json", "", 400)
	}
	request(t, p, "POST", "/containers/create", `{"HostConfig":{"NetworkMode":"bad?ref"}}`, 400)
	// Only API keys are structural. User label names keep their original case.
	for _, endpoint := range []string{"/networks/create", "/containers/create"} {
		p.engine = fakeEngine(func(r *http.Request) *http.Response {
			var o object
			if err := decode(r.Body, &o); err != nil {
				t.Fatal(err)
			}
			labels := field(o, "Labels")
			if labels[owner] != "a" || labels["name"] != "ok" {
				t.Fatal(labels)
			}
			return reply(201, object{})
		})
		request(t, p, "POST", endpoint, `{"Name":"test","Labels":{"io.dood.sandbox":"b","name":"ok"}}`, 201)
	}
}

func TestManagedName(t *testing.T) {
	id := strings.Repeat("a", 64)
	name, label := "mcp", ""
	p := &proxy{name: "omc", sandbox: sandbox{Manage: []string{"mcp"}}}
	p.engine = fakeEngine(func(r *http.Request) *http.Response {
		switch r.Method + " " + r.URL.Path {
		case "POST /v1.54/containers/create":
			if r.URL.RawQuery != "name=mcp" {
				t.Fatal(r.URL)
			}
			return reply(201, object{"Id": id})
		case "GET /containers/mcp/json", "GET /containers/" + id + "/json", "GET /v1.54/containers/" + id + "/json":
			return reply(200, object{"Id": id, "Name": "/" + name,
				"Config": object{"Env": []string{"private"}, "Labels": object{owner: label}}})
		case "DELETE /v1.54/containers/" + id:
			return reply(204, nil)
		default:
			t.Fatalf("unexpected %s %s", r.Method, r.URL)
			return nil
		}
	})
	request(t, p, "POST", "/containers/create?name=mcp", "{}", 201)
	request(t, p, "POST", "/containers/create?name=mcp&name=other", "{}", 400)
	for _, query := range []string{"", "?name=", "?name=MCP", "?name=mcp2"} {
		request(t, p, "POST", "/containers/create"+query, "{}", 403)
	}
	request(t, p, "POST", "/containers/create?name=mcp", `{"HostConfig":{"Privileged":true}}`, 403)
	if got := request(t, p, "GET", "/containers/mcp/json", "", 200); strings.Contains(got, "private") {
		t.Fatal(got)
	}
	request(t, p, "DELETE", "/containers/mcp?v=1", "", 403)
	request(t, p, "DELETE", "/containers/mcp?v=false", "", 204)
	request(t, p, "DELETE", "/containers/mcp", "", 204)
	label = "other"
	request(t, p, "DELETE", "/containers/mcp", "", 404)
	name, label = "renamed", "omc"
	request(t, p, "DELETE", "/containers/"+id, "", 403)
	request(t, p, "DELETE", "/containers/mcp", "", 403)
	p.Create = true
	request(t, p, "POST", "/containers/create?name=mcp", "{}", 201)
}

func TestRestartPolicy(t *testing.T) {
	const create = "/containers/create?name="
	const policy = `"HostConfig":{"RestartPolicy":{"Name":"on-failure","MaximumRetryCount":3}}`
	const body = `{` + policy + `}`
	p := &proxy{name: "a", sandbox: sandbox{Manage: []string{"api"}}}
	p.engine = fakeEngine(func(r *http.Request) *http.Response {
		var o object
		if err := decode(r.Body, &o); err != nil {
			t.Fatal(err)
		}
		rp := field(field(o, "HostConfig"), "RestartPolicy")
		if rp["Name"] != "on-failure" || rp["MaximumRetryCount"] != json.Number("3") {
			t.Fatal(rp)
		}
		return reply(201, object{})
	})
	request(t, p, "POST", create+"api", body, 201)
	request(t, p, "POST", create+"api-db-1", `{"Labels":{"com.docker.compose.project":"api"},`+policy+`}`, 201)
	p.Create = true
	request(t, p, "POST", create+"other", body, 403)
	request(t, p, "POST", create+"api", `{"Labels":{"com.docker.compose.project":"other"},`+policy+`}`, 403)
	p.Grants = map[string]grant{"svc": {strings.Repeat("a", 64), []string{"restart"}}}
	p.Permissions = []string{"container.restart"}
	request(t, p, "POST", create+"other", body, 403)
	p.Permissions = []string{"container.restart-policy"}
	request(t, p, "POST", create+"other", body, 201)
	request(t, p, "POST", "/containers/svc/update", `{"RestartPolicy":{"Name":"always"}}`, 403)
	p.Create = false
	request(t, p, "POST", create+"other", body, 403)
	p.Permissions = append(p.Permissions, "container.create")
	request(t, p, "POST", create+"other", body, 201)
}

func TestGrantInspect(t *testing.T) {
	id := strings.Repeat("a", 64)
	p := &proxy{name: "a", sandbox: sandbox{Grants: map[string]grant{"svc": {id, []string{"logs"}}}}}
	for _, out := range []string{id, "", strings.Repeat("b", 64)} {
		p.engine = fakeEngine(func(r *http.Request) *http.Response {
			if r.URL.Path != "/v1.54/containers/"+id+"/json" {
				t.Fatal(r.URL)
			}
			return reply(200, object{"Id": out, "Config": object{"Env": []string{"private"}, "Tty": true}, "Mounts": []string{"private"}})
		})
		want := 502
		if out == id {
			want = 200
		}
		for _, ref := range []string{"svc", id} {
			got := request(t, p, "GET", "/containers/"+ref+"/json", "", want)
			if strings.Contains(got, "private") || want == 200 && !strings.Contains(got, `"Name":"/svc"`) {
				t.Fatal(got)
			}
		}
	}
	// No exec permission: reject before attempting to parse the malformed body.
	request(t, p, "POST", "/containers/svc/exec", "{", 403)
}

func TestConfigChecks(t *testing.T) {
	for _, tc := range []struct {
		name, id string
		valid    bool
	}{
		{"a", strings.Repeat("a", 64), true}, {"a", "service", false}, {"a", "aabbcc112233", false}, {"a__b", strings.Repeat("a", 64), false},
	} {
		c := config{Engine: "/engine", Directory: "/dir", Sandboxes: map[string]sandbox{tc.name: {Grants: map[string]grant{"svc": {tc.id, []string{"exec"}}}}}}
		if (c.validate() == nil) != tc.valid {
			t.Fatal(tc)
		}
	}
}

func TestTransport(t *testing.T) {
	p := &proxy{name: "a", sandbox: sandbox{Create: true}, engine: fakeEngine(func(r *http.Request) *http.Response {
		if r.Header.Get("Upgrade") != "" || r.URL.RawPath != "" {
			t.Fatalf("unexpected upgrade or raw path: %v", r)
		}
		if r.URL.Path == "/v1.54/version" {
			return reply(200, object{})
		}
		return reply(500, object{})
	})}
	r := httptest.NewRequest("GET", "/v1.54/%76ersion", nil)
	r.Header.Set("Connection", "Upgrade")
	r.Header.Set("Upgrade", "tcp")
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	request(t, p, "POST", "/containers/db/stop", "", 502)
	o := object{"Name": "/my-dood-a__app", "NetworkSettings": object{"Networks": object{"dood-a__dood-a__net": true}}}
	p.rename(o)
	if o["Name"] != "/my-dood-a__app" || field(field(o, "NetworkSettings"), "Networks")["dood-a__net"] != true {
		t.Fatal(o)
	}
}

func TestImagePermissions(t *testing.T) {
	p := &proxy{name: "a", engine: fakeEngine(func(r *http.Request) *http.Response {
		switch r.URL.Path {
		case "/v1.54/images/create":
			if r.URL.Query().Get("fromImage") != "busybox" {
				t.Fatal(r.URL)
			}
		case "/v1.54/images/busybox/json", "/v1.54/grpc", "/v1.54/session":
		default:
			t.Fatal(r.URL)
		}
		return reply(200, object{})
	})}
	const pull = "/images/create?fromImage=busybox&tag=latest"
	request(t, p, "POST", pull, "", 403)
	p.Permissions = []string{"image.pull"}
	request(t, p, "POST", pull, "", 200)
	request(t, p, "GET", "/images/busybox/json", "", 403)
	for _, path := range []string{"/images/create?fromSrc=-", pull + "&fromSrc=-", pull + "&fromImage=other", "/images/load", "/images/prune", "/build/prune"} {
		request(t, p, "POST", path, "", 403)
	}
	request(t, p, "POST", pull, "archive", 403)
	for _, permission := range []bool{false, true} {
		if permission {
			p.Manage = []string{"mcp"}
		}
		for _, path := range []string{"/grpc", "/session"} {
			r := httptest.NewRequest("POST", "/v1.54"+path, nil)
			r.Header.Set("Upgrade", "h2c")
			r.Header.Set("Connection", "Upgrade")
			w := httptest.NewRecorder()
			p.ServeHTTP(w, r)
			if (w.Code == 200) != permission {
				t.Fatal(path, w.Code)
			}
		}
	}
	request(t, p, "GET", "/images/busybox/json", "", 200)
	request(t, p, "DELETE", "/images/busybox", "", 403)
	if !buildRPC("/moby.buildkit.v1.Control/Solve") || buildRPC("/moby.buildkit.v1.Control/Prune") {
		t.Fatal("unexpected BuildKit policy")
	}
}

func TestProjectResources(t *testing.T) {
	p := &proxy{name: "a", sandbox: sandbox{Manage: []string{"api"}}}
	p.engine = fakeEngine(func(r *http.Request) *http.Response {
		switch r.URL.Path {
		case "/v1.54/volumes/create":
			var o object
			if err := decode(r.Body, &o); err != nil || str(o, "Name") != "dood-a__state" || str(field(o, "Labels"), owner) != "a" {
				t.Fatal(o, err)
			}
			return reply(201, o)
		case "/volumes/dood-a__state":
			return reply(200, object{"Name": "dood-a__state", "Labels": object{owner: "a", project: "other"}, "Driver": "local"})
		case "/v1.54/containers/json":
			return reply(200, []object{
				{"Names": []string{"/dood-a__app"}, "Labels": object{owner: "a", project: "api"}},
				{"Names": []string{"/other"}, "Labels": object{owner: "b", project: "api"}},
				{"Names": []string{"/wrong"}, "Labels": object{owner: "a", project: "api2"}},
			})
		default:
			t.Fatalf("unexpected %s", r.URL)
		}
		return nil
	})
	const spec = `"Name":"state","Labels":{"com.docker.compose.project":"api"}`
	request(t, p, "POST", "/volumes/create", "{"+spec+"}", 201)
	for _, extra := range []string{`"Driver":"remote"`, `"DriverOpts":{"device":"/data"}`} {
		request(t, p, "POST", "/volumes/create", "{"+spec+","+extra+"}", 403)
	}
	request(t, p, "DELETE", "/volumes/state", "", 404)
	request(t, p, "POST", "/containers/create?name=api", `{"Labels":{"com.docker.compose.project":"other"}}`, 403)
	body := request(t, p, "GET", "/containers/json", "", 200)
	if !strings.Contains(body, `"/app"`) || strings.Contains(body, "other") || strings.Contains(body, "wrong") {
		t.Fatal(body)
	}
}

func TestSharedNetwork(t *testing.T) {
	netID, childID := strings.Repeat("a", 64), strings.Repeat("b", 64)
	net := object{"Id": netID, "Name": "shared-bridge", "Labels": object{"secret": "hidden"},
		"Containers": object{"private": object{"Name": "other-service"}}}
	p := &proxy{name: "omc", sandbox: sandbox{Networks: []string{"shared-bridge"}, Manage: []string{"akasha"}}}
	p.engine = fakeEngine(func(r *http.Request) *http.Response {
		switch r.Method + " " + r.URL.Path {
		case "GET /networks/shared-bridge", "GET /networks/" + netID, "GET /v1.54/networks/" + netID:
			return reply(200, net)
		case "GET /v1.54/networks":
			return reply(200, []object{net, {"Name": "unrelated"}})
		case "GET /containers/akasha/json":
			return reply(200, object{"Id": childID, "Name": "/akasha", "Config": object{"Labels": object{owner: "omc"}}})
		case "POST /v1.54/networks/" + netID + "/connect":
			var o object
			if err := decode(r.Body, &o); err != nil || str(o, "Container") != childID {
				t.Fatal(o, err)
			}
			return reply(200, object{})
		case "POST /v1.54/containers/create":
			var o object
			if err := decode(r.Body, &o); err != nil || str(field(o, "HostConfig"), "NetworkMode") != "shared-bridge" {
				t.Fatal(o, err)
			}
			return reply(201, object{"Id": childID})
		default:
			t.Fatalf("unexpected %s %s", r.Method, r.URL)
			return nil
		}
	})
	const path = "/networks/shared-bridge"
	const spec = `{"HostConfig":{"NetworkMode":"shared-bridge"}}`
	for _, url := range []string{"/networks", path, "/networks/" + netID} {
		got := request(t, p, "GET", url, "", 200)
		if !strings.Contains(got, netID) || strings.Contains(got, "unrelated") || strings.Contains(got, "Containers") || strings.Contains(got, "secret") {
			t.Fatal(got)
		}
	}
	request(t, p, "POST", "/containers/create?name=akasha", spec, 201)
	request(t, p, "POST", "/containers/create?name=other", spec, 403)
	request(t, p, "POST", path+"/connect", `{"Container":"akasha"}`, 200)
	request(t, p, "POST", path+"/connect", `{"Container":"akasha","EndpointConfig":{"Links":["peer"]}}`, 403)
	request(t, p, "POST", path+"/disconnect", `{"Container":"akasha"}`, 403)
	p.Manage = nil
	request(t, p, "POST", "/containers/create?name=akasha", spec, 403)
	request(t, p, "POST", path+"/connect", `{"Container":"akasha"}`, 403)
	p.Create = true
	request(t, p, "DELETE", path, "", 403)
	request(t, p, "DELETE", "/networks/"+netID, "", 403)
	request(t, p, "POST", "/networks/create", `{"Name":"shared-bridge"}`, 403)
	net["Name"] = "different"
	request(t, p, "POST", "/containers/create", spec, 403)
	net["Name"], net["Labels"] = "shared-bridge", object{owner: "another"}
	request(t, p, "POST", "/containers/create", spec, 403)
}
