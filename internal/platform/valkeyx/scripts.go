package valkeyx

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"

	"github.com/valkey-io/valkey-go"
)

// ErrScriptNotFound is returned by Exec for a script not embedded in this
// package (B03 adds apply_trip_position.lua as a new file).
var ErrScriptNotFound = errors.New("valkeyx: script not found")

//go:embed scripts/*.lua
var scriptFS embed.FS

// Scripts holds the embedded Lua scripts, keyed by file name without .lua.
type Scripts struct {
	scripts map[string]*valkey.Lua
}

// LoadScripts reads every scripts/*.lua, creates a Lua script for each and
// warms it up with SCRIPT LOAD. A SCRIPT LOAD failure is not fatal because
// Lua.Exec falls back from EVALSHA to EVAL automatically.
func LoadScripts(ctx context.Context, c valkey.Client) (*Scripts, error) {
	s := &Scripts{scripts: make(map[string]*valkey.Lua)}
	for _, name := range Names() {
		src, err := scriptFS.ReadFile("scripts/" + name + ".lua")
		if err != nil {
			return nil, fmt.Errorf("valkeyx: read script %s: %w", name, err)
		}
		lua := valkey.NewLuaScript(string(src))
		s.scripts[name] = lua
		_ = c.Do(ctx, c.B().ScriptLoad().Script(string(src)).Build()).Error()
	}
	return s, nil
}

// Has reports whether a script with this name is embedded.
func (s *Scripts) Has(name string) bool {
	if s == nil {
		return false
	}
	_, ok := s.scripts[name]
	return ok
}

// staticErrorCtx makes c.Do return a ValkeyResult carrying err without
// contacting the server. valkey-go has no public constructor for an error
// result in the Go 1.23-compatible versions, but Client.Do returns
// newErrResult(ctx.Err()) when the context is already failed.
type staticErrorCtx struct {
	context.Context
	err error
}

func (c staticErrorCtx) Err() error { return c.err }

// Exec runs a script by name via EVALSHA with automatic EVAL fallback
// (valkey.Lua.Exec). An unknown name yields ErrScriptNotFound.
func (s *Scripts) Exec(ctx context.Context, c valkey.Client, name string, keys, args []string) valkey.ValkeyResult {
	if s == nil {
		return c.Do(staticErrorCtx{Context: ctx, err: ErrScriptNotFound}, c.B().Ping().Build())
	}
	lua, ok := s.scripts[name]
	if !ok {
		return c.Do(staticErrorCtx{Context: ctx, err: ErrScriptNotFound}, c.B().Ping().Build())
	}
	return lua.Exec(ctx, c, keys, args)
}

// Names returns the sorted names of all embedded Lua scripts.
func Names() []string {
	entries, err := scriptFS.ReadDir("scripts")
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		path := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(path, ".lua") {
			continue
		}
		names = append(names, strings.TrimSuffix(path, ".lua"))
	}
	sort.Strings(names)
	return names
}

var _ fs.FS = scriptFS
