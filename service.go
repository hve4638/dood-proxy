package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type service struct {
	Secrets []string
	Volumes []string
	mounts  serviceMounts
}

type serviceMount struct {
	source string
	secret bool
}

type serviceMounts map[string]serviceMount // container destination -> host mount

// Only check metadata. Docker mounts the file without sending its contents to dood.
func (m serviceMount) check() error {
	info, err := os.Lstat(m.source)
	if err != nil {
		return err
	}
	if m.secret && !info.Mode().IsRegular() {
		return fmt.Errorf("secret %q must be a regular file", m.source)
	}
	if !m.secret && !info.IsDir() {
		return fmt.Errorf("volume %q must be a directory", m.source)
	}
	return nil
}

func (mounts serviceMounts) checkTarget(target string) error {
	target = filepath.Clean(target)
	for dst := range mounts {
		if target == dst || target == "/" || strings.HasPrefix(target, dst+"/") || strings.HasPrefix(dst, target+"/") {
			return fmt.Errorf("mount conflicts with service path %q", dst)
		}
	}
	return nil
}

func (s *service) prepare() error {
	s.mounts = serviceMounts{}
	if err := s.mounts.add(s.Volumes, false); err != nil {
		return err
	}
	return s.mounts.add(s.Secrets, true)
}

func (mounts serviceMounts) add(entries []string, secret bool) error {
	for _, entry := range entries {
		src, dst, _ := strings.Cut(entry, ":")
		if !filepath.IsAbs(src) || !filepath.IsAbs(dst) || src == "/" || dst == "/" ||
			filepath.Clean(src) != src || filepath.Clean(dst) != dst || strings.Contains(dst, ":") {
			return fmt.Errorf("expected absolute host:container paths, got %q", entry)
		}
		if err := mounts.checkTarget(dst); err != nil {
			return err
		}
		for _, other := range mounts {
			if secret && !other.secret && strings.HasPrefix(src, other.source+"/") {
				return fmt.Errorf("secret %q is inside a writable service volume", src)
			}
		}
		m := serviceMount{source: src, secret: secret}
		if err := m.check(); err != nil {
			return err
		}
		mounts[dst] = m
	}
	return nil
}

// Compose can use temporary container names during replacement. Never give
// the mounts to every container in a managed project.
func (s *sandbox) serviceMounts(name string, labels object) serviceMounts {
	if proj := str(labels, project); proj != "" {
		if proj != str(labels, "com.docker.compose.service") {
			return nil
		}
		return s.services[proj]
	}
	return s.services[name]
}
