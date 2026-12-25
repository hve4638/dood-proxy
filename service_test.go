package main

import (
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestServiceMounts(t *testing.T) {
	dir := t.TempDir()
	keyPath, data := dir+"/token", dir+"/data"
	if err := os.WriteFile(keyPath, []byte("private-token"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(data, 0700); err != nil {
		t.Fatal(err)
	}
	policy := `
engine: /engine
directory: /sockets
services:
  akasha:
    secrets: [` + keyPath + `:/run/secrets/key]
    volumes: [` + data + `:/data]
roles:
  manager: {manage: [akasha, other]}
  dev: {create: true}
sandboxes:
  omc: {roles: [manager]}
  dev: {roles: [dev]}
`
	for _, pair := range [][2]string{
		{keyPath, data}, {data, keyPath}, {keyPath, "relative"}, {keyPath, dir + "/missing"},
		{data, dir}, {":/data]", ":/run/secrets]"}, {":/data]", ":/data:ro]"},
		{"akasha:", "bad/name:"}, {"secrets:", "secret:"},
	} {
		var c config
		if c.load(strings.NewReader(strings.Replace(policy, pair[0], pair[1], 1)), false) == nil {
			t.Fatalf("accepted %v", pair)
		}
	}
	var c config
	if err := c.load(strings.NewReader(policy), false); err != nil {
		t.Fatal(err)
	}
	if err := c.resolve(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	p := &proxy{name: "omc", sandbox: c.Sandboxes["omc"]}
	var got []any
	p.engine = fakeEngine(func(r *http.Request) *http.Response {
		if r.URL.Path != "/v1.54/containers/create" {
			t.Fatal(r.URL)
		}
		var o object
		if err := decode(r.Body, &o); err != nil || o["Env"] != nil {
			t.Fatal(err, o)
		}
		got, _ = field(o, "HostConfig")["Mounts"].([]any)
		return reply(201, object{})
	})
	const create = "/containers/create?name=akasha"
	request(t, p, "POST", create, "{}", 201)
	if len(got) != 2 {
		t.Fatal(got)
	}
	var mounts []any
	for _, item := range got {
		m := item.(object)
		ro := m["Target"] == "/run/secrets/key"
		if m["Type"] != "bind" || m["ReadOnly"] != ro || ro && m["Source"] != keyPath || !ro && (m["Target"] != "/data" || m["Source"] != data) {
			t.Fatal(m)
		}
		mounts = append(mounts, object{"Type": "bind", "Source": m["Source"], "Destination": m["Target"], "RW": !ro})
	}
	child := object{"Name": "/akasha", "Mounts": mounts}
	if err := p.recheckMounts(t.Context(), child); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{
		`"Binds":["other:/data"]`, `"Binds":["other:/data/nested"]`, `"Tmpfs":{"/run/secrets":""}`,
		`"Mounts":[{"Source":"other","Target":"/run/secrets/key","Type":"volume"}]`,
	} {
		request(t, p, "POST", create, `{"HostConfig":{`+h+`}}`, 403)
	}
	request(t, p, "POST", "/containers/create?name=other", "{}", 201)
	if len(got) != 0 {
		t.Fatal("unrelated container got service mounts")
	}
	request(t, p, "POST", "/containers/create?name=akasha-db-1", `{"Labels":{"com.docker.compose.project":"akasha","com.docker.compose.service":"db"}}`, 201)
	if len(got) != 0 {
		t.Fatal("sidecar got service mounts")
	}
	dev := &proxy{name: "dev", sandbox: c.Sandboxes["dev"], engine: p.engine}
	request(t, dev, "POST", create, "{}", 201)
	if len(got) != 0 {
		t.Fatal("create alone gave access to service mounts")
	}
	child["Mounts"] = mounts[:1]
	if p.recheckMounts(t.Context(), child) == nil {
		t.Fatal("missing service mount accepted")
	}
	child["Mounts"] = mounts
	m := mounts[0].(object)
	m["RW"] = m["RW"] == false
	if p.recheckMounts(t.Context(), child) == nil {
		t.Fatal("changed mount mode accepted")
	}
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	request(t, p, "POST", create, "{}", 403)
}
