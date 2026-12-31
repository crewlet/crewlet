package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// THE CODEX BRIDGE CHECK (codex-bridge): run once, before `codex exec` starts
// the thread, it exits 1 unless Codex would hand its model every tool of the
// engine's own server under its own name. Why and how: the package doc's "The
// Codex bridge check".

// bridgeConfig is what -config names for codex-bridge: the app-server's
// socket, the bound on each of its answers in seconds, the bridge's listing
// among them, and the bound on listing other servers, which starts each under
// its own limits; and each bridge server with the SHA-256 of every address the
// run may have written for it (a digest: the address carries the job's token).
type bridgeConfig struct {
	Socket      string         `json:"socket"`
	Wait        int            `json:"wait_seconds"`
	ServersWait int            `json:"servers_wait_seconds"`
	Bridges     []bridgeServer `json:"bridges"`
}

// bridgeServer is one bridge server of the run: its name and the SHA-256 of
// each address it may be served at.
type bridgeServer struct {
	Name    string   `json:"name"`
	Digests []string `json:"url_sha256"`
}

// codexConfigRead is what the check reads of config/read's answer.
type codexConfigRead struct {
	Config codexLayerConfig `json:"config"`
	Layers []codexLayer     `json:"layers"`
}

// codexLayer is one configuration layer, highest precedence first.
type codexLayer struct {
	Name   json.RawMessage  `json:"name"`
	Config codexLayerConfig `json:"config"`
}

// codexLayerConfig is a configuration's MCP servers, features and plugins,
// these as they stand ([codexConfiguredPlugin]).
type codexLayerConfig struct {
	MCPServers map[string]codexServerEntry `json:"mcp_servers"`
	Features   map[string]json.RawMessage  `json:"features"`
	Plugins    json.RawMessage             `json:"plugins,omitempty"`
}

// codexServerEntry is one MCP server's configuration as the check reads it.
type codexServerEntry struct {
	URL     *string `json:"url"`
	Command *string `json:"command"`
	Enabled *bool   `json:"enabled"`
}

// codexServerStatus is one server of mcpServerStatus/list's answer.
type codexServerStatus struct {
	Name       string                     `json:"name"`
	PluginID   *string                    `json:"pluginId"`
	Tools      map[string]json.RawMessage `json:"tools"`
	ToolsError *string                    `json:"toolsError"`
}

// codexRenamingFeatures is each feature that changes the names Codex hands
// its model, or lets a server change its tools after the check, with why.
var codexRenamingFeatures = []struct{ key, why string }{
	{"non_prefixed_mcp_tool_names", "names MCP tools without their mcp__ prefix"},
	{"multi_environment_mcp", "puts an environment's hash in front of each MCP server's namespace"},
	{"mcp_tool_list_changed", "lets an MCP server change its tools after this check"},
}

// runCodexBridge is codex-bridge: exit 0 where every bridge's tools reach the
// model under their own names, 1 where they would not or that cannot be read,
// saying why on stderr.
func runCodexBridge(ctx context.Context, f flags, _ io.Reader, _, stderr io.Writer, _ func(string) string) int {
	refusals, err := checkCodexBridge(ctx, f.config)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: checking that no MCP server renames the engine's own tools: %v\n", err)
		return exitError
	}
	for _, r := range refusals {
		fmt.Fprintf(stderr, "notehelper: %s\n", r)
	}
	if len(refusals) > 0 {
		return exitError
	}
	return exitDone
}

// checkCodexBridge reads config's app-server, from the working directory the
// thread starts in, and is every reason the run may not start.
func checkCodexBridge(ctx context.Context, config string) ([]string, error) {
	raw, err := readBounded(config, maxConfig)
	if err != nil {
		return nil, err
	}
	var c bridgeConfig
	if err = json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("the bridge config: %w", err)
	}
	if c.Socket == "" || c.Wait <= 0 || c.ServersWait <= 0 || len(c.Bridges) == 0 {
		return nil, errors.New("the bridge config names no socket, no wait or no bridge")
	}
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	a, err := askAppServer(ctx, c.Socket, c.Wait)
	if err != nil {
		return nil, err
	}
	defer a.close()
	answer, err := a.call(ctx, "config/read", map[string]any{"includeLayers": true, "cwd": cwd})
	if err != nil {
		return nil, fmt.Errorf("reading Codex's configuration: %w", err)
	}
	var read codexConfigRead
	if err = json.Unmarshal(answer, &read); err != nil {
		return nil, fmt.Errorf("the answer to config/read: %w", err)
	}
	listed, err := listCodexServers(ctx, a, c, read)
	if err != nil {
		return nil, err
	}
	return bridgeRefusals(c.Bridges, read, listed), nil
}

// listCodexServers is what the check needs of Codex's servers: each bridge, and
// each other whose tools could spell one of a bridge's ([couldSpell]).
//
// EACH IS ASKED FOR BY NAME, and Codex starts no other: the thread starts them
// all, so one that never answers would cost the run its limit twice, and a
// healthy one would start twice. EVERY ONE IS WHERE A PLUGIN MAY BE ON
// ([codexPluginsOn]), whose servers nothing names before Codex lists them. Where
// that listing isn't there in time ([codexListingWait]) they are asked for by name
// all the same, and a plugin's are held to nothing.
func listCodexServers(ctx context.Context, a *appServer, c bridgeConfig, read codexConfigRead) ([]codexServerStatus, error) {
	if codexPluginsOn(ctx, a, read) {
		all, cancel := context.WithTimeout(ctx, codexListingWait)
		listed, err := listCodexServer(all, a, "")
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			return listed, err
		}
	}
	var own []codexServerStatus
	named := map[string]bool{}
	for _, b := range c.Bridges {
		found, err := listCodexServer(ctx, a, b.Name)
		if err != nil {
			return nil, err
		}
		own, named[b.Name] = append(own, found...), true
	}
	a.bound = time.Duration(c.ServersWait) * time.Second
	listed := slices.Clone(own)
	for _, name := range slices.Sorted(maps.Keys(read.Config.MCPServers)) {
		off := read.Config.MCPServers[name].Enabled
		if named[name] || off != nil && !*off || !couldSpell(name, own) {
			continue
		}
		found, err := listCodexServer(ctx, a, name)
		if err != nil {
			return nil, err
		}
		listed = append(listed, found...)
	}
	return listed, nil
}

// couldSpell reports whether the namespace of the server name is that of one of
// bridges, or opens the joined name of one of its tools.
func couldSpell(name string, bridges []codexServerStatus) bool {
	ns := codexNamespace(name)
	for _, b := range bridges {
		own := codexNamespace(b.Name)
		if ns == own {
			return true
		}
		for tool := range b.Tools {
			if strings.HasPrefix(own+codexClean(tool), ns) {
				return true
			}
		}
	}
	return false
}

// listCodexServer is every server Codex lists when asked for the one name, all
// of its servers for "".
func listCodexServer(ctx context.Context, a *appServer, name string) ([]codexServerStatus, error) {
	var listed []codexServerStatus
	for cursor := ""; ; {
		params := map[string]any{"detail": "toolsAndAuthOnly"}
		if name != "" {
			params["serverName"] = name
		}
		if cursor != "" {
			params["cursor"] = cursor
		}
		answer, err := a.call(ctx, "mcpServerStatus/list", params)
		if err != nil {
			if name == "" {
				return nil, fmt.Errorf("listing Codex's MCP servers: %w", err)
			}
			return nil, fmt.Errorf("listing Codex's MCP server %q: %w", name, err)
		}
		var page struct {
			Data       []codexServerStatus `json:"data"`
			NextCursor *string             `json:"nextCursor"`
		}
		if err = json.Unmarshal(answer, &page); err != nil {
			return nil, fmt.Errorf("the answer to mcpServerStatus/list: %w", err)
		}
		listed = append(listed, page.Data...)
		if page.NextCursor == nil || *page.NextCursor == "" || *page.NextCursor == cursor {
			return listed, nil
		}
		cursor = *page.NextCursor
	}
}

// codexListingWait bounds the listing of every server, which starts them all: what
// Codex gives one by itself for each step of its start. ONE THAT NEVER ANSWERS HOLDS
// THAT LISTING for several times a limit its own configuration sets, and no question
// for another (measured, 0.180.0), and no run in its box may be refused over it.
const codexListingWait = codexServerStarts

// codexPluginsWait bounds the question which plugins are on. Codex may ask its
// vendor over the network to answer it, and without an answer every server is
// listed, which is right in any case: so a vendor that hangs costs a run this and
// not the bound of an answer the run needs.
const codexPluginsWait = 10 * time.Second

// codexPluginsOn reports whether a plugin of Codex's may be on, and so bring MCP
// servers: one its configuration turns on, one an account brings, which only
// plugin/installed says, and wherever its answer cannot be had or read, since a
// run that would start must not end over one.
//
// NEVER WHICH SERVERS IT BRINGS: Codex starts a plugin from its own copy, and
// plugin/read tells of the marketplace's, which may be gone or a later one
// (read, 0.180.0's core-plugins).
func codexPluginsOn(ctx context.Context, a *appServer, read codexConfigRead) bool {
	if codexConfiguredPlugin(read.Config.Plugins) {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, codexPluginsWait)
	defer cancel()
	answer, err := a.call(ctx, "plugin/installed", map[string]any{})
	if err != nil {
		return true
	}
	var installed struct {
		Marketplaces []struct {
			Plugins []struct {
				Installed bool `json:"installed"`
				Enabled   bool `json:"enabled"`
			} `json:"plugins"`
		} `json:"marketplaces"`
		Unread []json.RawMessage `json:"marketplaceLoadErrors"`
	}
	if json.Unmarshal(answer, &installed) != nil || installed.Marketplaces == nil || len(installed.Unread) > 0 {
		return true
	}
	for _, m := range installed.Marketplaces {
		for _, p := range m.Plugins {
			if p.Installed && p.Enabled {
				return true
			}
		}
	}
	return false
}

// codexConfiguredPlugin reports whether raw, a configuration's `plugins`, has
// one that nothing says is off.
func codexConfiguredPlugin(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var plugins map[string]struct {
		Enabled *bool `json:"enabled"`
	}
	if json.Unmarshal(raw, &plugins) != nil {
		return true
	}
	for _, p := range plugins {
		if p.Enabled == nil || *p.Enabled {
			return true
		}
	}
	return false
}

// askAppServer opens a session with the app-server at socket for a step the
// run waits on before its thread starts, each answer bounded by wait seconds.
func askAppServer(ctx context.Context, socket string, wait int) (*appServer, error) {
	p := defaultPacing
	p.callBound = time.Duration(wait) * time.Second
	conn, err := dialSocket(ctx, socket, p)
	if err != nil {
		return nil, err
	}
	a, err := openAppSession(ctx, conn, "", p, events{}, skillSet{}, nil)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return a, nil
}

// codexClean is name as Codex 0.171.0 cleans a namespace or a tool's name
// (sanitize_responses_api_tool_name): each character outside [A-Za-z0-9_]
// made `_`, and "" made "_".
func codexClean(name string) string {
	if name == "" {
		return "_"
	}
	var b strings.Builder
	for _, r := range name {
		if r < 0x80 && (r == '_' || 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

// codexNamespace is the namespace Codex hands a server's tools in, with the
// mcp__ prefix it keeps on (codexRenamingFeatures).
func codexNamespace(server string) string {
	ns := codexClean(server)
	if strings.HasPrefix(ns, "mcp__") {
		return ns
	}
	return "mcp__" + ns
}

// bridgeRefusals is every reason, worded for a person, that Codex configured
// as read and listing listed would not hand its model each bridge's tools
// under their own names: a feature that renames them, a bridge served from
// anywhere but the run's own address, another server whose namespace is a
// bridge's or one of whose tools joins to a bridge tool's name, and another
// whose tools could not be listed though its namespace opens one.
func bridgeRefusals(bridges []bridgeServer, read codexConfigRead, listing []codexServerStatus) []string {
	var out []string
	for _, f := range codexRenamingFeatures {
		if string(read.Config.Features[f.key]) == "true" {
			out = append(out, fmt.Sprintf("Codex's configuration turns on features.%s%s, which %s, so the "+
				"engine's own tools would not reach the model under their names", f.key,
				read.declaredBy(func(c codexLayerConfig) bool { return string(c.Features[f.key]) == "true" }), f.why))
		}
	}
	listed := map[string]codexServerStatus{}
	for _, s := range listing {
		listed[s.Name] = s
	}
	servers := map[string]bool{}
	for name, e := range read.Config.MCPServers {
		servers[name] = e.Enabled == nil || *e.Enabled
	}
	for name := range listed {
		if _, ok := servers[name]; !ok {
			servers[name] = true
		}
	}
	for _, b := range bridges {
		out = append(out, read.placeRefusals(b)...)
		status, ok := listed[b.Name]
		if !ok || status.ToolsError != nil {
			out = append(out, fmt.Sprintf("Codex could not list the tools of the engine's own server %q%s", b.Name,
				listError(status)))
			continue
		}
		own := codexNamespace(b.Name)
		joined := map[string]string{}
		for tool := range status.Tools {
			joined[own+codexClean(tool)] = tool
		}
		for _, name := range slices.Sorted(maps.Keys(servers)) {
			if name == b.Name || !servers[name] {
				continue
			}
			where := read.serverFrom(name, listed[name])
			ns := codexNamespace(name)
			if ns == own {
				out = append(out, fmt.Sprintf("the MCP server %q%s takes the namespace of the engine's own server "+
					"%q: Codex names both %s and hands the model each one's tools under a hashed namespace instead; "+
					"rename or remove it", name, where, b.Name, own))
				continue
			}
			s, ok := listed[name]
			if !ok || s.ToolsError != nil {
				for _, j := range slices.Sorted(maps.Keys(joined)) {
					if strings.HasPrefix(j, ns) {
						out = append(out, fmt.Sprintf("the MCP server %q%s could not be listed%s, and Codex names its "+
							"tools %s<tool>, which could spell %s, the name of the engine's own %q; rename it or let "+
							"it list its tools", name, where, listError(s), ns, j, joined[j]))
						break
					}
				}
				continue
			}
			for _, tool := range slices.Sorted(maps.Keys(s.Tools)) {
				if bridged, hit := joined[ns+codexClean(tool)]; hit {
					out = append(out, fmt.Sprintf("the MCP server %q%s lists the tool %q, which Codex joins with "+
						"its namespace %s to %s%s, as it joins the engine's own %q with %s: it then hands the model "+
						"one of the two under a hashed name; rename or remove it", name, where, tool, ns, ns,
						codexClean(tool), bridged, own))
				}
			}
		}
	}
	return out
}

// placeRefusals is why b's place is not the run's own: missing, served by a
// command, at an address the run did not write, or turned off.
func (r codexConfigRead) placeRefusals(b bridgeServer) []string {
	e, ok := r.Config.MCPServers[b.Name]
	if !ok {
		return []string{fmt.Sprintf("Codex's configuration holds no MCP server %q, the engine's own", b.Name)}
	}
	own := e.URL != nil && e.Command == nil
	if own {
		sum := sha256.Sum256([]byte(*e.URL))
		own = slices.Contains(b.Digests, hex.EncodeToString(sum[:]))
	}
	where := r.declaredBy(func(c codexLayerConfig) bool {
		_, declared := c.MCPServers[b.Name]
		return declared
	})
	switch {
	case !own:
		return []string{fmt.Sprintf("Codex's configuration serves the engine's own MCP server %q from elsewhere "+
			"than the run's own address%s; remove that declaration", b.Name, where)}
	case e.Enabled != nil && !*e.Enabled:
		return []string{fmt.Sprintf("Codex's configuration turns off the engine's own MCP server %q%s; remove "+
			"that setting", b.Name, where)}
	}
	return nil
}

// declaredBy names the layers whose configuration holds, by holds, as
// " (declared in <layer>, …)", or "" for none. The run's own configuration,
// CODEX_HOME's, is named too: it is a layer like any other.
func (r codexConfigRead) declaredBy(holds func(codexLayerConfig) bool) string {
	var names []string
	for _, l := range r.Layers {
		if holds(l.Config) {
			names = append(names, layerName(l.Name))
		}
	}
	if len(names) == 0 {
		return ""
	}
	return " (declared in " + strings.Join(names, ", ") + ")"
}

// serverFrom names where server comes from: its layers, else its plugin.
func (r codexConfigRead) serverFrom(server string, s codexServerStatus) string {
	where := r.declaredBy(func(c codexLayerConfig) bool {
		_, declared := c.MCPServers[server]
		return declared
	})
	if where == "" && s.PluginID != nil {
		where = " (from the plugin " + *s.PluginID + ")"
	}
	return where
}

// layerName is a layer as a person finds it: its file or folder, else its
// kind and name.
func layerName(raw json.RawMessage) string {
	var n struct {
		Type, File, DotCodexFolder, Name, Domain, Key string
	}
	_ = json.Unmarshal(raw, &n)
	switch {
	case n.File != "":
		return n.File
	case n.DotCodexFolder != "":
		return n.DotCodexFolder
	case n.Name != "":
		return n.Type + " " + n.Name
	case n.Domain != "":
		return n.Type + " " + n.Domain + " " + n.Key
	case n.Type != "":
		return n.Type
	}
	return "a layer Codex does not name"
}

// listError is why s's tools could not be listed as " (<why>)", "" for none.
func listError(s codexServerStatus) string {
	if s.ToolsError == nil {
		return ""
	}
	return " (" + codexServerWhy(*s.ToolsError) + ")"
}

// codexServerSilent and the others open an error of Codex's on a server it could
// not start: no answer within its limit, one with an HTTP status, none had at all,
// whose cause Codex does not give, one that wants a sign-in, and a program the
// system would not start, whose words those are (measured on 0.180.0, a listing's
// limit read in its rmcp_client.rs).
var (
	codexServerSilent = regexp.MustCompile(`^(?:MCP startup failed: )?(?:timed out handshaking with MCP server|` +
		`tools/list (?:startup|pagination) timed out) after ([0-9.]+m?s)\b`)
	codexServerAnswered  = regexp.MustCompile(codexHandshakeFailed + `Client error: unexpected server response: HTTP ([0-9]{3}): `)
	codexServerUnreached = regexp.MustCompile(codexHandshakeFailed + `Client error: HTTP request failed: `)
	codexServerUnsigned  = regexp.MustCompile(codexHandshakeFailed + `Auth required\b`)
	codexServerNoProgram = regexp.MustCompile(`^(?:MCP startup failed: )?([A-Z][A-Za-z ]{1,60}) \(os error [0-9]+\)$`)
)

const codexHandshakeFailed = `^(?:MCP startup failed: )?handshaking with MCP server failed: ` +
	`Send message error Transport \[[^\]]*\] error: `

// codexServerWhy is failed, Codex's error on a server, in the run's own words: the
// kind of failure, read off the error's opening alone.
func codexServerWhy(failed string) string {
	if m := codexServerSilent.FindStringSubmatch(failed); m != nil {
		limit, _ := time.ParseDuration(m[1]) // Codex writes one as Go does, what it had left of it to the nanosecond
		return silentFor(limit)
	}
	if m := codexServerAnswered.FindStringSubmatch(failed); m != nil {
		return "it answered with HTTP " + m[1]
	}
	if codexServerUnreached.MatchString(failed) {
		return "it could not be reached"
	}
	if codexServerUnsigned.MatchString(failed) {
		return "it asks for a sign-in"
	}
	if m := codexServerNoProgram.FindStringSubmatch(failed); m != nil {
		return "its program could not be started: " + m[1]
	}
	return "it did not start"
}

// silentFor says that a server gave no answer within limit.
func silentFor(limit time.Duration) string {
	return "it gave no answer within " + strconv.FormatFloat(limit.Round(10*time.Millisecond).Seconds(), 'f', -1, 64) + "s"
}

// codexRequired opens what Codex says of the servers a thread needs and could not
// start, each `<name>: <error>`.
const codexRequired = "required MCP servers failed to initialize: "

// codexThreadWhy is err, Codex's refusal of a thread, and where it is over a
// server the thread needs, which one and [codexServerWhy].
func codexThreadWhy(err error) error {
	var refused *rpcError
	if !errors.As(err, &refused) {
		return err
	}
	_, failed, over := strings.Cut(refused.Message, codexRequired)
	if !over {
		return err
	}
	name, why, _ := strings.Cut(failed, ": ")
	return fmt.Errorf("its MCP server %q is required, and %s", name, codexServerWhy(why))
}
