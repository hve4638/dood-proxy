package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"

	"go.yaml.in/yaml/v3"
)

type role struct {
	Permissions []string
	Create      bool
	Manage      []string
	Networks    []string
	Grants      []struct {
		Targets []string
		Allow   []string
	}
}

type config struct {
	Engine    string
	Directory string
	Roles     map[string]role    `json:"-"`
	Services  map[string]service `json:"-"`
	Sandboxes map[string]sandbox
}

type sandbox struct {
	Permissions []string `yaml:"-" json:"-"`
	Parent      string
	Share       []string         // exact mount destinations in Parent
	Roles       []string         `json:"-"`
	Create      bool             `yaml:"-" json:"-"`
	Manage      []string         `yaml:"-" json:"-"`
	Networks    []string         `yaml:"-" json:"-"`
	Grants      map[string]grant `yaml:"-"`
	services    map[string]serviceMounts
}

type grant struct {
	ID    string
	Allow []string
}

var (
	key      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)
	fullID   = regexp.MustCompile(`^[a-f0-9]{64}$`)
	resource = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
)

// Keep the original JSON schema and its implicit child-management permission
// separate from YAML. A YAML sandbox starts with no permissions.
func (c *config) load(r io.Reader, legacy bool) error {
	var decode func(any) error
	if legacy {
		d := json.NewDecoder(r)
		d.DisallowUnknownFields()
		decode = d.Decode
	} else {
		d := yaml.NewDecoder(r)
		d.KnownFields(true)
		decode = d.Decode
	}
	if err := decode(c); err != nil {
		return err
	}
	if decode(new(any)) != io.EOF {
		return fmt.Errorf("expected one configuration document")
	}
	for name, svc := range c.Services {
		if len(name) < 2 || !resource.MatchString(name) || fullID.MatchString(name) {
			return fmt.Errorf("invalid service name %q", name)
		}
		if err := svc.prepare(); err != nil {
			return fmt.Errorf("service %q: %w", name, err)
		}
		c.Services[name] = svc
	}
	for name, s := range c.Sandboxes {
		s.Create = legacy
		if !legacy && s.Parent == "" {
			s.Parent = name
		}
		c.Sandboxes[name] = s
	}
	return c.validate()
}

var serviceActions = []string{"exec", "logs", "start", "stop", "restart"}

const restartPolicy = "container.restart-policy"

var permissions = []string{
	"image.inspect", "image.pull", "image.build",
	"network.create", "network.inspect", "network.list", "network.remove",
	"volume.create", "volume.inspect", "volume.list", "volume.mount", "volume.remove",
	"container.create", "container.inspect", "container.list", "container.remove",
	"container.start", "container.stop", "container.restart", restartPolicy, "container.kill", "container.rename",
	"container.logs", "container.exec", "container.attach", "container.wait", "container.resize",
}

// These permissions cover sandbox-owned resources. Host containers require
// a separate exact-name match or a pinned grant.
func (s *sandbox) allows(action string) bool {
	return (s.Create && action != restartPolicy) || slices.Contains(s.Permissions, action)
}

func (s *sandbox) image(action string) bool {
	return len(s.Manage) != 0 || s.allows("image."+action)
}

const project = "com.docker.compose.project"

func (s *sandbox) inProject(labels object) bool {
	return slices.Contains(s.Manage, str(labels, project))
}

func checkActions(ops []string) error {
	if len(ops) == 0 {
		return fmt.Errorf("empty allow list")
	}
	for _, op := range ops {
		if !slices.Contains(serviceActions, op) {
			return fmt.Errorf("invalid grant %q", op)
		}
	}
	return nil
}

func (c config) validate() error {
	if !filepath.IsAbs(c.Engine) || !filepath.IsAbs(c.Directory) || len(c.Sandboxes) == 0 {
		return fmt.Errorf("set absolute engine and directory paths and at least one sandbox")
	}
	for name, role := range c.Roles {
		if !key.MatchString(name) {
			return fmt.Errorf("invalid role name %q", name)
		}
		for _, action := range role.Permissions {
			if !slices.Contains(permissions, action) {
				return fmt.Errorf("role %q: unknown permission %q", name, action)
			}
		}
		for _, target := range role.Manage {
			if len(target) < 2 || !resource.MatchString(target) || fullID.MatchString(target) {
				return fmt.Errorf("role %q: manage requires an exact container name, got %q", name, target)
			}
		}
		for _, network := range role.Networks {
			if !resource.MatchString(network) || fullID.MatchString(network) || slices.Contains([]string{"host", "none", "default", "bridge"}, network) {
				return fmt.Errorf("role %q: networks requires an exact user-defined network name, got %q", name, network)
			}
		}
		for _, g := range role.Grants {
			if len(g.Targets) == 0 {
				return fmt.Errorf("role %q: no targets", name)
			}
			for _, target := range g.Targets {
				if !resource.MatchString(target) {
					return fmt.Errorf("role %q: invalid target %q", name, target)
				}
			}
			if err := checkActions(g.Allow); err != nil {
				return fmt.Errorf("role %q: %w", name, err)
			}
		}
	}
	for name, s := range c.Sandboxes {
		for _, role := range s.Roles {
			if _, ok := c.Roles[role]; !ok {
				return fmt.Errorf("sandbox %q: unknown role %q", name, role)
			}
		}
		if !key.MatchString(name) {
			return fmt.Errorf("invalid sandbox key %q", name)
		}
		if s.Parent != "" && !resource.MatchString(s.Parent) {
			return fmt.Errorf("%s: invalid parent name or ID", name)
		}
		for _, path := range s.Share {
			if s.Parent == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" || path == "/var/run/docker.sock" || path == "/run/docker.sock" {
				return fmt.Errorf("%s: share requires parent and a specific workspace mount", name)
			}
		}
		seen := map[string]bool{}
		for alias, g := range s.Grants {
			if !key.MatchString(alias) || !fullID.MatchString(g.ID) || seen[g.ID] {
				return fmt.Errorf("%s: check grant alias and unique full ID for %q", name, alias)
			}
			seen[g.ID] = true
			if err := checkActions(g.Allow); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
	}
	return nil
}

// Merge permissions once, never while serving a Docker request.
func (s *sandbox) addRole(r role) {
	s.Create = s.Create || r.Create
	s.Permissions = append(s.Permissions, r.Permissions...)
	s.Manage = append(s.Manage, r.Manage...)
	s.Networks = append(s.Networks, r.Networks...)
	for _, rule := range r.Grants {
		for _, target := range rule.Targets {
			g := s.Grants[target]
			for _, op := range rule.Allow {
				if !slices.Contains(g.Allow, op) {
					g.Allow = append(g.Allow, op)
				}
			}
			s.Grants[target] = g
		}
	}
}

// Pin grants on each configuration load. Managed names are checked on each request.
func (c config) resolve(ctx context.Context, engine http.RoundTripper) error {
	client := proxy{engine: engine}
	ids := map[string]string{}
	for name, s := range c.Sandboxes {
		if len(s.Roles) == 0 {
			continue
		}
		s.Grants = map[string]grant{}
		for _, roleName := range s.Roles {
			s.addRole(c.Roles[roleName])
		}
		s.services = map[string]serviceMounts{}
		for _, target := range s.Manage {
			s.services[target] = c.Services[target].mounts
		}
		aliases := map[string]string{}
		for target, g := range s.Grants {
			if slices.Contains(s.Manage, target) {
				return fmt.Errorf("sandbox %q: use either manage or grants for %q", name, target)
			}
			id := ids[target]
			if id == "" {
				o, err := client.get(ctx, "/containers/"+target+"/json")
				if err == missing {
					return fmt.Errorf("sandbox %q: grant target %q does not exist on %s", name, target, c.Engine)
				}
				if err != nil {
					return fmt.Errorf("sandbox %q: cannot resolve target %q: %w", name, target, err)
				}
				id = str(o, "Id")
				if !fullID.MatchString(id) || (target != id && str(o, "Name") != "/"+target) {
					return fmt.Errorf("target %q requires an exact name or full ID", target)
				}
				ids[target] = id
			}
			if other := aliases[id]; other != "" {
				return fmt.Errorf("%s: use one name for %q and %q", name, other, target)
			}
			aliases[id] = target
			g.ID = id
			s.Grants[target] = g
		}
		c.Sandboxes[name] = s
	}
	return nil
}
