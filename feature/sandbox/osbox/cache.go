package osbox

import (
	"fmt"
	"os"
	"path/filepath"
)

// cacheDir is the workspace's cache folder (Options.Cache), created and added
// to p as a writable mount at its own path; "" when the host names none. Like
// a WriteAllow folder, it may never be "/" or the host user's home or a folder
// holding it.
func (s *Sandbox) cacheDir(workspace string, p *Policy) (string, error) {
	if s.opts.Cache == nil || workspace == "" {
		return "", nil
	}
	c := s.opts.Cache(workspace)
	if c == "" {
		return "", nil
	}
	if !filepath.IsAbs(c) {
		return "", fmt.Errorf("os sandbox: cache %q is not an absolute path", c)
	}
	if err := os.MkdirAll(c, 0o700); err != nil {
		return "", fmt.Errorf("os sandbox: cache: %w", err)
	}
	real, ok := writableFolder(c)
	if !ok {
		return "", fmt.Errorf("os sandbox: cache %s may not be / or hold the home folder", c)
	}
	for _, m := range p.Mounts {
		if m.Source == real {
			return real, nil
		}
	}
	p.Mounts = append(p.Mounts, Mount{Source: real, Target: real})
	return real, nil
}

// cacheEnv points the content-addressed build and package caches of the
// common toolchains at the shared cache folder; the caller's own values win.
// Only caches built for concurrent users are named: Go's build and module
// caches (locked, keyed by action and module version), npm's cacache, the
// pnpm store and bun's cache (keyed by content) and pip's. A cargo target, a
// virtualenv or node_modules belongs to one checkout and stays out, and so
// does CARGO_HOME, whose bin/ would run in every workspace sharing it. It is
// called before homeCaches, so these win over the home's defaults.
func cacheEnv(env map[string]string, cache string) {
	if cache == "" {
		return
	}
	for k, v := range map[string]string{
		"GOCACHE":               filepath.Join(cache, "go-build"),
		"GOMODCACHE":            filepath.Join(cache, "go-mod"),
		"npm_config_cache":      filepath.Join(cache, "npm"),
		"npm_config_store_dir":  filepath.Join(cache, "pnpm-store"),
		"BUN_INSTALL_CACHE_DIR": filepath.Join(cache, "bun"),
		"PIP_CACHE_DIR":         filepath.Join(cache, "pip"),
	} {
		if env[k] == "" {
			env[k] = v
		}
	}
}
