package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Docker decodes struct fields case-insensitively. Reject alternate spellings
// before checking or rewriting a field. Labels and other user keys stay opaque.
func exactKeys(o object, names ...string) error {
	for k := range o {
		for _, name := range names {
			if k != name && strings.EqualFold(k, name) {
				return fmt.Errorf("%w: use field %q", badRequest, name)
			}
		}
	}
	return nil
}

func (p *proxy) label(o object) {
	labels := field(o, "Labels")
	if labels == nil {
		labels = object{}
		o["Labels"] = labels
	}
	labels[owner] = p.name
}

// The CLI sends many defaults even for "docker run IMAGE". Remove unused
// fields instead of passing them through. Reject non-default options explicitly.
func keep(o object, allowed ...string) error {
	for k, v := range o {
		if slices.Contains(allowed, k) {
			continue
		}
		delete(o, k)
		switch v {
		case nil, false, "", json.Number("0"):
			continue
		}
		if items, ok := v.([]any); ok && len(items) == 0 {
			continue
		}
		if fields, ok := v.(object); ok && len(fields) == 0 {
			continue
		}
		return fmt.Errorf("unsupported option %q", k)
	}
	return nil
}

func hostOptions(h object, allowRestart bool) error {
	// Empty arrays explicitly disable Docker's defaults. Only null or absent is OK.
	if h["MaskedPaths"] != nil || h["ReadonlyPaths"] != nil {
		return fmt.Errorf("system path overrides disabled")
	}
	if err := exactKeys(h, "Privileged", "Binds", "Mounts", "NetworkMode", "SecurityOpt", "MaskedPaths", "ReadonlyPaths"); err != nil {
		return err
	}
	for _, k := range []string{"PidMode", "IpcMode", "UTSMode", "UsernsMode", "CgroupnsMode"} {
		if h[k] != nil && h[k] != "" && h[k] != "private" {
			return fmt.Errorf("unsupported %s", k)
		}
	}
	if h["MemorySwappiness"] == json.Number("-1") {
		delete(h, "MemorySwappiness")
	}
	if log := field(h, "LogConfig"); log != nil {
		if err := keep(log); err != nil {
			return fmt.Errorf("custom logging disabled")
		}
	}
	if !allowRestart && h["RestartPolicy"] != nil {
		restart := field(h, "RestartPolicy")
		if restart == nil {
			return badRequest
		}
		if str(restart, "Name") == "no" {
			delete(restart, "Name")
		}
		if err := keep(restart); err != nil {
			return fmt.Errorf("automatic restart requires manage or container.restart-policy")
		}
		delete(h, "RestartPolicy")
	}
	return keep(h, "Binds", "Mounts", "NetworkMode", "PortBindings", "PublishAllPorts",
		"PidMode", "IpcMode", "UTSMode", "UsernsMode", "CgroupnsMode",
		"AutoRemove", "RestartPolicy", "ConsoleSize", "ReadonlyRootfs", "Init", "CapDrop", "ShmSize", "Tmpfs",
		"Dns", "DnsOptions", "DnsSearch", "ExtraHosts", "GroupAdd", "Ulimits",
		"Memory", "MemoryReservation", "MemorySwap", "PidsLimit", "CpuShares", "CpuQuota", "CpuPeriod", "NanoCpus", "CpusetCpus", "CpusetMems")
}

func (p *proxy) createNetwork(o object) error {
	if !p.allows("network.create") && !p.inProject(field(o, "Labels")) {
		return denied
	}
	if err := exactKeys(o, "Labels", "Name", "Driver", "Options", "ConfigFrom", "IPAM"); err != nil {
		return err
	}
	name := str(o, "Name")
	if slices.Contains(p.Networks, name) {
		return fmt.Errorf("network %q is external", name)
	}
	driver := str(o, "Driver")
	if !resource.MatchString(name) || (driver != "" && driver != "bridge") || o["ConfigFrom"] != nil {
		return fmt.Errorf("only ordinary bridge networks supported")
	}
	if ipam := field(o, "IPAM"); ipam != nil {
		if str(ipam, "Driver") == "default" {
			delete(ipam, "Driver")
		}
		if err := keep(ipam); err != nil {
			return fmt.Errorf("custom IPAM disabled")
		}
	}
	if err := keep(o, "Name", "Labels", "Driver", "Internal", "EnableIPv4", "EnableIPv6", "CheckDuplicate"); err != nil {
		return err
	}
	p.label(o)
	o["Name"] = p.prefix() + name
	return nil
}

func (p *proxy) create(r *http.Request) error {
	q := r.URL.Query()
	name := q.Get("name")
	if len(q["name"]) > 1 || name != "" && !resource.MatchString(name) {
		return badRequest
	}
	if _, reserved := p.Grants[name]; reserved {
		return fmt.Errorf("name %s reserved for grant", name)
	}
	return edit(r, func(o object) error {
		// Only explicit container names can address a host service. Compose
		// resources stay in this sandbox even when the project name matches.
		exact := slices.Contains(p.Manage, name)
		labels := field(o, "Labels")
		managed := p.inProject(labels) || (exact && str(labels, project) == "")
		if !managed && !p.allows("container.create") {
			return fmt.Errorf("container name or Compose project not permitted")
		}
		if name != "" && !exact {
			q.Set("name", p.prefix()+name)
		}
		r.URL.RawQuery = q.Encode()
		return p.containerOptions(r.Context(), o, p.serviceMounts(name, labels), managed || p.allows(restartPolicy))
	})
}

func (p *proxy) containerOptions(ctx context.Context, o object, service serviceMounts, allowRestart bool) error {
	if err := exactKeys(o, "Labels", "HostConfig", "Volumes", "NetworkingConfig"); err != nil {
		return err
	}
	if err := exactKeys(field(o, "NetworkingConfig"), "EndpointsConfig"); err != nil {
		return err
	}
	p.label(o)
	h := field(o, "HostConfig")
	if h == nil && len(service) > 0 {
		h = object{}
		o["HostConfig"] = h
	}
	if err := hostOptions(h, allowRestart); err != nil {
		return err
	}
	if err := p.mounts(ctx, h, service); err != nil {
		return err
	}
	if len(field(o, "Volumes")) > 0 {
		return fmt.Errorf("use an explicit bind mount or a named volume")
	}
	nets := field(field(o, "NetworkingConfig"), "EndpointsConfig")
	renamed := object{}
	mode := str(h, "NetworkMode")
	for ref, endpoint := range nets {
		opts, ok := endpoint.(object)
		if !ok && endpoint != nil {
			return badRequest
		}
		if err := keep(opts, "Aliases"); err != nil {
			return err
		}
		real, err := p.networkName(ctx, ref)
		if err != nil {
			return err
		}
		renamed[real] = endpoint
	}
	if len(renamed) > 0 {
		field(o, "NetworkingConfig")["EndpointsConfig"] = renamed
	}
	if mode != "" {
		real, err := p.networkName(ctx, mode)
		if err != nil {
			return err
		}
		h["NetworkMode"] = real
	}
	return nil
}

func (p *proxy) networkName(ctx context.Context, ref string) (string, error) {
	switch ref {
	case "default", "bridge", "none":
		return ref, nil
	case "host":
		return "", fmt.Errorf("host networking disabled")
	}
	o, err := p.network(ctx, ref, "network.inspect")
	// Docker run treats a 404 from container creation as a missing image.
	if err == missing {
		return "", fmt.Errorf("network %q not found or not allowed in this sandbox", ref)
	}
	if err != nil {
		return "", err
	}
	return str(o, "Name"), nil
}

func (p *proxy) createVolume(o object) error {
	if !p.allows("volume.create") && !p.inProject(field(o, "Labels")) {
		return denied
	}
	name, driver := str(o, "Name"), str(o, "Driver")
	if !resource.MatchString(name) || (driver != "" && driver != "local") {
		return fmt.Errorf("only named local volumes supported")
	}
	if err := keep(o, "Name", "Driver", "Labels"); err != nil {
		return err
	}
	p.label(o)
	o["Name"] = p.prefix() + name
	return nil
}

func (p *proxy) volume(ctx context.Context, name, action string) (object, error) {
	if !resource.MatchString(name) || !p.allows(action) && len(p.Manage) == 0 {
		return nil, denied
	}
	o, err := p.get(ctx, "/volumes/"+p.prefix()+name)
	// Pre-create implicit volumes so Docker cannot create an unlabelled volume.
	if err == missing && action == "volume.mount" && p.allows("volume.create") && p.allows(action) {
		v := object{"Name": name}
		if err := p.createVolume(v); err != nil {
			return nil, err
		}
		body, errJSON := json.Marshal(v)
		if errJSON != nil {
			return nil, errJSON
		}
		o, err = p.engineObject(ctx, "POST", "/volumes/create", bytes.NewReader(body))
	}
	if err != nil {
		return nil, err
	}
	labels := field(o, "Labels")
	if str(o, "Name") != p.prefix()+name || str(labels, owner) != p.name || !p.allows(action) && !p.inProject(labels) {
		return nil, missing
	}
	if str(o, "Driver") != "local" || len(field(o, "Options")) != 0 {
		return nil, denied
	}
	return o, nil
}

func (p *proxy) mounts(ctx context.Context, h object, service serviceMounts) error {
	var parent object
	source := func(src string, ro bool, volume bool) (string, error) {
		if volume {
			o, err := p.volume(ctx, src, "volume.mount")
			return str(o, "Name"), err
		}
		if len(p.Share) == 0 {
			return "", fmt.Errorf("no workspace shared")
		}
		if parent == nil {
			var err error
			parent, err = p.get(ctx, "/containers/"+p.Parent+"/json")
			if err != nil {
				return "", fmt.Errorf("parent inspect: %w", err)
			}
		}
		return p.translate(parent, src, ro)
	}
	binds, _ := h["Binds"].([]any)
	mounts, _ := h["Mounts"].([]any)
	for dst := range field(h, "Tmpfs") {
		if err := service.checkTarget(dst); err != nil {
			return err
		}
	}
	for i, raw := range binds {
		parts := strings.Split(fmt.Sprint(raw), ":")
		if len(parts) < 2 || len(parts) > 3 || (len(parts) == 3 && parts[2] != "ro" && parts[2] != "rw") {
			return fmt.Errorf("expected source:target[:ro|rw]")
		}
		if err := service.checkTarget(parts[1]); err != nil {
			return err
		}
		var err error
		parts[0], err = source(parts[0], len(parts) == 3 && parts[2] == "ro", !filepath.IsAbs(parts[0]))
		if err != nil {
			return err
		}
		binds[i] = strings.Join(parts, ":")
	}
	for _, raw := range mounts {
		m, _ := raw.(object)
		if err := exactKeys(m, "Type", "Source", "Target", "ReadOnly", "BindOptions", "VolumeOptions"); err != nil {
			return err
		}
		if err := service.checkTarget(str(m, "Target")); err != nil {
			return err
		}
		options := field(m, "BindOptions")
		if err := exactKeys(options, "Propagation", "ReadOnlyNonRecursive"); err != nil {
			return err
		}
		typ := str(m, "Type")
		if typ != "volume" && typ != "bind" || str(options, "Propagation") != "" || options["ReadOnlyNonRecursive"] == true {
			return fmt.Errorf("only ordinary bind mounts and named volumes supported")
		}
		if err := keep(field(m, "VolumeOptions"), "NoCopy"); err != nil {
			return err
		}
		var err error
		m["Source"], err = source(str(m, "Source"), m["ReadOnly"] == true, typ == "volume")
		if err != nil {
			return err
		}
	}
	for dst, m := range service {
		if err := m.check(); err != nil {
			return err
		}
		mounts = append(mounts, object{"Type": "bind", "Source": m.source, "Target": dst, "ReadOnly": m.secret})
	}
	if len(service) > 0 {
		h["Mounts"] = mounts
	}
	return nil
}

// Match on path components. Never reinterpret sandbox-only paths on the host.
func (p *proxy) translate(parent object, src string, ro bool) (string, error) {
	mounts, _ := parent["Mounts"].([]any)
	if !filepath.IsAbs(src) {
		return "", fmt.Errorf("expected an absolute bind source, got %q", src)
	}
	src = filepath.Clean(src)
	var best object
	for _, v := range mounts {
		m, _ := v.(object)
		dst := str(m, "Destination")
		if (src == dst || strings.HasPrefix(src, dst+"/")) && len(dst) > len(str(best, "Destination")) {
			best = m
		}
	}
	dst := str(best, "Destination")
	if str(best, "Type") != "bind" || !slices.Contains(p.Share, dst) {
		return "", fmt.Errorf("%q outside shared bind mounts", src)
	}
	if !ro && best["RW"] != true {
		return "", fmt.Errorf("%q is read-only", src)
	}
	for _, v := range mounts {
		m, _ := v.(object)
		if strings.HasPrefix(str(m, "Destination"), src+"/") {
			return "", fmt.Errorf("nested mounts under %q", src)
		}
	}
	// The host chose the bind root. Lstat each component below it because
	// Lstat on the final path alone would follow intermediate symlinks.
	host := str(best, "Source")
	if !filepath.IsAbs(host) {
		return "", upstream
	}
	if src == dst {
		return host, nil
	}
	for part := range strings.SplitSeq(strings.TrimPrefix(src, dst+"/"), "/") {
		host = filepath.Join(host, part)
		dst = filepath.Join(dst, part)
		info, err := os.Lstat(host)
		if err != nil {
			return "", fmt.Errorf("cannot inspect %q: check that it exists and is accessible", dst)
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return "", fmt.Errorf("%q must be a regular file or directory", dst)
		}
	}
	return host, nil
}

// The filesystem can change between create and start, or while stopped.
func (p *proxy) recheckMounts(ctx context.Context, child object) error {
	var parent object
	service := p.serviceMounts(strings.TrimPrefix(str(child, "Name"), "/"), field(field(child, "Config"), "Labels"))
	matched := 0
	mounts, _ := child["Mounts"].([]any)
	for _, v := range mounts {
		m, _ := v.(object)
		if want, ok := service[str(m, "Destination")]; ok {
			if str(m, "Type") != "bind" || str(m, "Source") != want.source || m["RW"] != !want.secret {
				return fmt.Errorf("service mounts changed, recreate the container")
			}
			if err := want.check(); err != nil {
				return err
			}
			matched++
			continue
		}
		if str(m, "Type") != "bind" {
			continue
		}
		if len(p.Share) == 0 {
			return denied
		}
		if parent == nil {
			var err error
			parent, err = p.get(ctx, "/containers/"+p.Parent+"/json")
			if err != nil {
				return err
			}
		}
		roots, _ := parent["Mounts"].([]any)
		src := str(m, "Source")
		var path string
		for _, item := range roots {
			root, _ := item.(object)
			dst := str(root, "Destination")
			rel, err := filepath.Rel(str(root, "Source"), src)
			if err == nil && filepath.IsLocal(rel) && slices.Contains(p.Share, dst) {
				path = filepath.Join(dst, rel)
				break
			}
		}
		resolved, err := p.translate(parent, path, m["RW"] == false)
		if err != nil {
			return err
		}
		if resolved != src {
			return denied
		}
	}
	if matched != len(service) {
		return fmt.Errorf("service mounts changed, recreate the container")
	}
	return nil
}
