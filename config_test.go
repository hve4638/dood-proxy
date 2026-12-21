package main

import (
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
)

const policy = `
engine: /engine
directory: /sockets
roles:
  logs:
    grants:
      - targets: [api, db]
        allow: [logs]
  dev:
    create: true
    grants:
      - targets: [api]
        allow: [logs, exec, restart]
sandboxes:
  agent-a:
    roles: [dev, logs, dev]
    share: [/work]
  agent-b:
    roles: [logs]
  agent-c: {}
`

func TestRoles(t *testing.T) {
	var c config
	if err := c.load(strings.NewReader(policy), false); err != nil {
		t.Fatal(err)
	}
	calls := 0
	engine := fakeEngine(func(r *http.Request) *http.Response {
		calls++
		switch r.URL.Path {
		case "/containers/api/json":
			return reply(200, object{"Id": strings.Repeat("a", 64), "Name": "/api"})
		case "/containers/db/json":
			return reply(200, object{"Id": strings.Repeat("b", 64), "Name": "/db"})
		default:
			t.Fatalf("unexpected request %v", r.URL)
			return nil
		}
	})
	if err := c.resolve(t.Context(), engine); err != nil {
		t.Fatal(err)
	}
	a, b, c0 := c.Sandboxes["agent-a"], c.Sandboxes["agent-b"], c.Sandboxes["agent-c"]
	if calls != 2 || !a.Create || b.Create || c0.Create || len(c0.Grants) != 0 {
		t.Fatalf("resolved %d times: %+v", calls, c.Sandboxes)
	}
	if a.Parent != "agent-a" || len(b.Share) != 0 || !slices.Equal(a.Share, []string{"/work"}) {
		t.Fatal(c.Sandboxes)
	}
	if !slices.Equal(a.Grants["api"].Allow, []string{"logs", "exec", "restart"}) ||
		!slices.Equal(a.Grants["db"].Allow, []string{"logs"}) || !slices.Equal(b.Grants["api"].Allow, []string{"logs"}) {
		t.Fatal(c.Sandboxes)
	}
	p := &proxy{"agent-b", b, engine}
	id, _, err := p.container(t.Context(), "api", "logs")
	if err != nil || id != strings.Repeat("a", 64) || calls != 2 {
		t.Fatal("name was not pinned at startup")
	}
	request(t, p, "POST", "/containers/"+id+"/exec", "{}", 403)
	request(t, p, "POST", "/containers/create", "{}", 403)
	request(t, p, "POST", "/networks/create", "{}", 403)
	request(t, p, "DELETE", "/containers/previous-child", "", 403)
	request(t, p, "GET", "/images/old/json", "", 403)
	if calls != 2 {
		t.Fatal("unexpected engine access")
	}
}

func TestRejectBadPolicies(t *testing.T) {
	for _, tc := range [][2]string{
		{"create: true", "permissions: [image.pul]"},
		{"create: true", "permissions: [volume.prune]"},
		{"create: true", "manage: ['*']"},
		{"create: true", "manage: [" + strings.Repeat("a", 64) + "]"},
		{"[dev, logs, dev]", "[absent]"},
		{"[logs, exec, restart]", "[delete]"},
		{"[api, db]", "[]"},
		{"[api, db]", "[bad/name]"},
		{"create: true", "creat: true"},
		{"create: true", "create: true\n    create: false"},
		{"agent-c: {}", "agent-c: {create: true}"},
		{"agent-c: {}", "agent-c: {grants: {}}"},
		{"agent-c: {}", "agent-c: {}\n---\nother: true"},
	} {
		var c config
		if err := c.load(strings.NewReader(strings.Replace(policy, tc[0], tc[1], 1)), false); err == nil {
			t.Errorf("accepted %q", tc[1])
		}
	}
	for _, res := range []*http.Response{reply(404, nil), reply(200, object{"Id": strings.Repeat("c", 64), "Name": "/different"})} {
		var c config
		if err := c.load(strings.NewReader(policy), false); err != nil {
			t.Fatal(err)
		}
		if err := c.resolve(t.Context(), fakeEngine(func(*http.Request) *http.Response { return res })); err == nil {
			t.Error("accepted missing or mismatched target")
		}
	}
}

func TestPermissions(t *testing.T) {
	const cfg = `
engine: /engine
directory: /sockets
roles:
  puller:
    permissions: [image.inspect, image.pull]
  builder:
    permissions: [image.build]
  observer:
    permissions: [container.list, volume.inspect]
sandboxes:
  a:
    roles: [puller, observer]
  b:
    roles: [builder]
`
	var c config
	if err := c.load(strings.NewReader(cfg), false); err != nil {
		t.Fatal(err)
	}
	if err := c.resolve(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	a, b := c.Sandboxes["a"], c.Sandboxes["b"]
	if !a.image("inspect") || !a.image("pull") || a.image("build") || !a.allows("container.list") || a.allows("container.create") {
		t.Fatal(a)
	}
	if !b.image("build") || b.image("pull") || b.allows("volume.inspect") {
		t.Fatal(b)
	}
}

func TestManage(t *testing.T) {
	const cfg = `
engine: /engine
directory: /sockets
roles:
  manager:
    manage: [internal-mcp-server]
sandboxes:
  omc:
    roles: [manager]
`
	var c config
	if err := c.load(strings.NewReader(cfg), false); err != nil {
		t.Fatal(err)
	}
	// No engine lookup at startup, even when the target does not exist.
	if err := c.resolve(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	s := c.Sandboxes["omc"]
	if s.Create || !slices.Equal(s.Manage, []string{"internal-mcp-server"}) {
		t.Fatal(s)
	}
	conflict := strings.Replace(cfg, "manage: [internal-mcp-server]", "manage: [api]\n    grants: [{targets: [api], allow: [logs]}]", 1)
	var other config
	if err := other.load(strings.NewReader(conflict), false); err != nil {
		t.Fatal(err)
	}
	if err := other.resolve(t.Context(), nil); err == nil {
		t.Fatal("accepted a managed name as a pinned grant")
	}
}

func TestExamples(t *testing.T) {
	for _, path := range []string{"example.yaml", "example.json"} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var c config
		legacy := strings.HasSuffix(path, ".json")
		if err := c.load(strings.NewReader(string(data)), legacy); err != nil {
			t.Fatal(err)
		}
		if err := c.resolve(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		if !c.Sandboxes["a"].Create || c.Sandboxes["b"].Create != legacy {
			t.Fatal(c.Sandboxes)
		}
	}
}
