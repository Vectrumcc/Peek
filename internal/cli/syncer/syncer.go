// Package syncer applies the hub's desired state to the local harnesses.
//
// Everything it installs is recorded in the manifest; items not in the
// manifest belong to the user and are never changed or removed. A desired
// item that collides with such a user item is taken over when the two are
// identical, and reported as a conflict otherwise.
package syncer

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/johannSo/Peek/internal/cli/config"
	"github.com/johannSo/Peek/internal/cli/harness"
	"github.com/johannSo/Peek/internal/cli/manifest"
	"github.com/johannSo/Peek/internal/protocol"
	"github.com/johannSo/Peek/internal/version"
)

// Client is the part of the hub API a sync needs (*hubclient.Client).
type Client interface {
	State(ctx context.Context) (protocol.DesiredState, error)
	DownloadSkill(ctx context.Context, url string) ([]byte, error)
	Report(ctx context.Context, r protocol.SyncReport) error
}

// Options tune a run.
type Options struct {
	// DryRun plans without writing anything, downloading skills or
	// reporting to the hub.
	DryRun bool
	// DataDir holds the manifest, skill cache and lock; default
	// config.DataDir().
	DataDir string
	// LockTimeout bounds the wait for a concurrent run; default 2 min.
	LockTimeout time.Duration
}

func (o *Options) defaults() {
	if o.DataDir == "" {
		o.DataDir = config.DataDir()
	}
	if o.LockTimeout <= 0 {
		o.LockTimeout = 2 * time.Minute
	}
}

// Item kinds and actions of protocol.ItemResult.
const (
	KindSkill   = "skill"
	KindMCP     = "mcp"
	KindAIProxy = "aiproxy"

	ActionInstalled = "installed"
	ActionUpdated   = "updated"
	// ActionAdopted: the user's own copy was identical, so peek manages it
	// from now on.
	ActionAdopted   = "adopted"
	ActionRemoved   = "removed"
	ActionUnchanged = "unchanged"
	ActionSkipped   = "skipped"
	ActionConflict  = "conflict"
	ActionError     = "error"
)

// Conflicts counts the items skipped because the user's own version is in
// the way.
func Conflicts(results []protocol.ItemResult) int {
	n := 0
	for _, r := range results {
		if r.Action == ActionConflict {
			n++
		}
	}
	return n
}

// gatewayName is the hub's own MCP entry.
const gatewayName = "peek"

const (
	msgConflict     = "your own version differs from the hub's; remove or rename it on this machine, then run `peek sync`"
	msgProxy        = "your own provider settings are in the way; remove them on this machine, then run `peek sync`"
	msgAdopted      = "already on this machine; managed by peek from now on"
	msgKept         = "was here before peek; left in place"
	msgProvided     = "provided via ~/.claude/skills"
	msgNotInstalled = "harness not installed; entry left in config"
)

// Run syncs the detected harnesses to the hub's desired state and reports
// the outcome to the hub. Harnesses that are no longer desired or detected
// lose the items we installed. An unreachable hub is an error before
// anything is written. With DryRun the planned results are returned and
// nothing is written or reported.
func Run(ctx context.Context, c Client, adapters []harness.Adapter, opts Options) (protocol.SyncReport, error) {
	opts.defaults()
	// Probe the hub before locking: an unreachable hub must not leave a lock
	// file (or any other trace) behind. That state is only a reachability
	// gate; it can be stale by the time we hold the lock (another run may
	// have applied a newer one meanwhile), so the state we apply is always
	// fetched again under the lock.
	if !opts.DryRun {
		if _, err := c.State(ctx); err != nil {
			return protocol.SyncReport{}, fmt.Errorf("fetch desired state: %w", err)
		}
		unlock, err := lock(ctx, opts.DataDir, opts.LockTimeout)
		if err != nil {
			return protocol.SyncReport{}, err
		}
		defer unlock()
	}
	state, err := c.State(ctx)
	if err != nil {
		return protocol.SyncReport{}, fmt.Errorf("fetch desired state: %w", err)
	}
	m, err := manifest.Load(opts.DataDir)
	if err != nil {
		return protocol.SyncReport{}, err
	}

	detected := detect(adapters)
	r := &runner{ctx: ctx, client: c, opts: opts, m: m}
	r.apply(adapters, state.Harnesses, detected)

	rep := protocol.SyncReport{
		Revision:   state.Revision,
		OK:         !HasErrors(r.results),
		Harnesses:  detected,
		CLIVersion: version.Version,
		Results:    r.results,
	}
	if opts.DryRun {
		return rep, nil
	}
	m.Revision = state.Revision
	m.LastSync = time.Now().UTC().Format(time.RFC3339)
	r.save()
	gcCache(opts.DataDir, m)
	errs := []error{r.saveErr}
	if err := c.Report(ctx, rep); err != nil {
		errs = append(errs, fmt.Errorf("send sync report: %w", err))
	}
	return rep, errors.Join(errs...)
}

// Uninstall removes every item in the manifest from the harnesses, then
// deletes the manifest and the skill cache. Items the user had before peek
// took them over are left in place and reported as skipped. Items that fail
// to uninstall come back as error results; they are left in place and
// forgotten.
func Uninstall(ctx context.Context, adapters []harness.Adapter, opts Options) ([]protocol.ItemResult, error) {
	opts.DryRun = false
	opts.defaults()
	unlock, err := lock(ctx, opts.DataDir, opts.LockTimeout)
	if err != nil {
		return nil, err
	}
	defer unlock()
	m, err := manifest.Load(opts.DataDir)
	if err != nil {
		return nil, err
	}
	r := &runner{ctx: ctx, opts: opts, m: m, leaving: true}
	r.apply(adapters, nil, detect(adapters))
	if err := manifest.Remove(opts.DataDir); err != nil {
		return r.results, err
	}
	return r.results, os.RemoveAll(cacheRoot(opts.DataDir))
}

// HasErrors reports whether any result is an error (conflicts are not).
func HasErrors(results []protocol.ItemResult) bool {
	return slices.ContainsFunc(results, func(r protocol.ItemResult) bool { return r.Action == ActionError })
}

// runner carries the state of one sync.
type runner struct {
	ctx     context.Context
	client  Client
	opts    Options
	m       *manifest.Manifest
	leaving bool // uninstalling: adopted items stay
	results []protocol.ItemResult
	saveErr error
}

func (r *runner) add(h protocol.Harness, kind, name, action, msg string) {
	r.results = append(r.results, protocol.ItemResult{Harness: h, Kind: kind, Name: name, Action: action, Message: msg})
}

// save persists the manifest after every change, so an interrupted sync
// never leaves our own items looking like the user's.
func (r *runner) save() {
	if r.opts.DryRun {
		return
	}
	if err := r.m.Save(r.opts.DataDir); err != nil && r.saveErr == nil {
		r.saveErr = fmt.Errorf("save manifest: %w", err)
	}
}

// apply walks the adapters in order. A harness is synced when it is in
// desired and detected; otherwise only our items are removed from it.
func (r *runner) apply(adapters []harness.Adapter, desired map[protocol.Harness]protocol.HarnessState, detected []protocol.Harness) {
	// OpenCode also loads ~/.claude/skills, so it must come after Claude
	// Code: what Claude Code really got decides what OpenCode skips.
	order := slices.Clone(adapters)
	slices.SortStableFunc(order, func(x, y harness.Adapter) int {
		return cmpBool(x.ID() == protocol.OpenCode, y.ID() == protocol.OpenCode)
	})
	for _, a := range order {
		id := a.ID()
		isDetected := slices.Contains(detected, id)
		hs, inState := desired[id]
		if !inState || !isDetected {
			if !r.manages(id) {
				continue
			}
			hs = protocol.HarnessState{}
		}
		var provided map[string]bool
		if id == protocol.OpenCode {
			provided = r.claudeSkills()
		}
		r.syncSkills(a, hs.Skills, provided)
		r.syncMCP(a, hs.MCP, isDetected)
		r.syncAIProxy(a, hs.AIProxy)
		r.secure(a, hs.MCP)
	}
}

// secure tightens the permissions of config files holding secrets we
// manage, on every sync, so a file the user (or another tool) made
// world-readable is fixed even when its content is already up to date.
func (r *runner) secure(a harness.Adapter, desired []protocol.MCPEntry) {
	if r.opts.DryRun {
		return
	}
	id := a.ID()
	var ours []protocol.MCPEntry
	for _, e := range desired {
		if slices.Contains(r.m.MCP[id], e.Name) {
			ours = append(ours, e)
		}
	}
	if err := a.SecureFiles(ours, r.m.AIProxy[id]); err != nil {
		r.add(id, KindMCP, "config-permissions", ActionError, err.Error())
	}
}

func cmpBool(x, y bool) int {
	switch {
	case x == y:
		return 0
	case x:
		return 1
	}
	return -1
}

// claudeSkills lists the skills present in ~/.claude/skills after this
// run's Claude Code pass: ours (installed, updated, adopted, unchanged) and the
// user's own (conflict). Failed installs are not, so OpenCode keeps its
// working copy.
func (r *runner) claudeSkills() map[string]bool {
	out := map[string]bool{}
	for _, res := range r.results {
		if res.Harness != protocol.ClaudeCode || res.Kind != KindSkill {
			continue
		}
		switch res.Action {
		case ActionInstalled, ActionUpdated, ActionAdopted, ActionUnchanged, ActionConflict:
			out[res.Name] = true
		}
	}
	return out
}

// detect lists the IDs of the adapters whose harness is installed.
func detect(adapters []harness.Adapter) []protocol.Harness {
	out := []protocol.Harness{}
	for _, a := range adapters {
		if a.Detect() {
			out = append(out, a.ID())
		}
	}
	return out
}

func (r *runner) manages(h protocol.Harness) bool {
	return len(r.m.Skills[h]) > 0 || len(r.m.MCP[h]) > 0 || r.m.AIProxy[h]
}

// syncSkills installs refs and removes managed skills no longer desired.
// Skills in provided reach the harness another way: no copy of ours.
func (r *runner) syncSkills(a harness.Adapter, refs []protocol.SkillRef, provided map[string]bool) {
	id := a.ID()
	want := map[string]protocol.SkillRef{}
	for _, ref := range refs {
		if _, dup := want[ref.Name]; !dup {
			want[ref.Name] = ref
		}
	}
	names := make([]string, 0, len(want)+len(r.m.Skills[id]))
	for n := range want {
		names = append(names, n)
	}
	for n := range r.m.Skills[id] {
		if _, ok := want[n]; !ok {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	for _, n := range names {
		_, managed := r.m.Skills[id][n]
		ref, wanted := want[n]
		switch {
		case wanted && provided[n] && managed:
			r.removeSkill(a, n, msgProvided)
		case wanted && provided[n]:
			r.add(id, KindSkill, n, ActionUnchanged, msgProvided)
		case wanted:
			r.syncSkill(a, ref)
		case r.leaving && r.m.IsAdopted(id, KindSkill, n):
			r.add(id, KindSkill, n, ActionSkipped, msgKept)
		default:
			r.removeSkill(a, n, "")
		}
	}
}

func (r *runner) syncSkill(a harness.Adapter, ref protocol.SkillRef) {
	id := a.ID()
	if err := checkSkillRef(ref); err != nil {
		r.add(id, KindSkill, ref.Name, ActionError, err.Error())
		return
	}
	target := filepath.Join(a.SkillsDir(), ref.Name)
	have, managed := r.m.Skills[id][ref.Name]
	present := exists(target)
	action := ActionInstalled
	switch {
	case present && !managed && dirHash(target) == ref.Hash:
		if !r.opts.DryRun {
			r.setSkill(id, ref)
			r.m.SetAdopted(id, KindSkill, ref.Name, true)
			r.save()
		}
		r.add(id, KindSkill, ref.Name, ActionAdopted, msgAdopted)
		return
	case present && !managed:
		r.add(id, KindSkill, ref.Name, ActionConflict, msgConflict)
		return
	case managed && have == ref.Hash && intact(target):
		r.add(id, KindSkill, ref.Name, ActionUnchanged, "")
		return
	case managed && have != ref.Hash:
		action = ActionUpdated
	}
	if r.opts.DryRun {
		r.add(id, KindSkill, ref.Name, action, "")
		return
	}
	src, err := r.cached(ref)
	if err == nil {
		err = installDir(src, a.SkillsDir(), ref.Name)
	}
	if err != nil {
		r.add(id, KindSkill, ref.Name, ActionError, err.Error())
		return
	}
	r.setSkill(id, ref)
	r.save()
	r.add(id, KindSkill, ref.Name, action, "")
}

// setSkill records ref as installed by us.
func (r *runner) setSkill(id protocol.Harness, ref protocol.SkillRef) {
	if r.m.Skills[id] == nil {
		r.m.Skills[id] = map[string]string{}
	}
	r.m.Skills[id][ref.Name] = ref.Hash
}

func (r *runner) removeSkill(a harness.Adapter, name, msg string) {
	id := a.ID()
	if r.opts.DryRun {
		r.add(id, KindSkill, name, ActionRemoved, msg)
		return
	}
	if validSkillName(name) {
		if err := os.RemoveAll(filepath.Join(a.SkillsDir(), name)); err != nil {
			r.add(id, KindSkill, name, ActionError, err.Error())
			return
		}
	}
	delete(r.m.Skills[id], name)
	r.m.SetAdopted(id, KindSkill, name, false)
	r.save()
	r.add(id, KindSkill, name, ActionRemoved, msg)
}

// syncMCP applies entries and removes owned entries no longer desired.
// detected is false when the harness is gone and only cleanup runs.
func (r *runner) syncMCP(a harness.Adapter, entries []protocol.MCPEntry, detected bool) {
	id := a.ID()
	owned := r.m.MCP[id]
	if r.leaving {
		owned = slices.DeleteFunc(slices.Clone(owned), func(n string) bool {
			kept := r.m.IsAdopted(id, KindMCP, n)
			if kept {
				r.add(id, KindMCP, n, ActionSkipped, msgKept)
			}
			return kept
		})
	}
	if len(entries) == 0 && len(owned) == 0 {
		return
	}
	entries = dedupeMCP(entries)
	current, err := a.ListMCP()
	var plan harness.MCPPlan
	if err == nil {
		plan, err = a.PlanMCP(entries, owned)
	}
	if err != nil {
		failed := names(entries)
		for _, n := range owned {
			if !slices.Contains(failed, n) {
				failed = append(failed, n)
			}
		}
		for _, n := range failed {
			r.add(id, KindMCP, n, ActionError, err.Error())
		}
		return
	}
	planned := func(n string) string {
		switch {
		case slices.Contains(plan.Conflicts, n):
			return ActionConflict
		case slices.Contains(plan.Adopt, n):
			return ActionAdopted
		case !slices.Contains(plan.Upsert, n):
			return ActionUnchanged
		}
		if _, existed := current[n]; existed {
			return ActionUpdated
		}
		return ActionInstalled
	}
	removals := slices.Sorted(slices.Values(plan.Remove))

	if r.opts.DryRun || len(plan.Upsert) == 0 && len(plan.Adopt) == 0 && len(removals) == 0 {
		var newOwned []string
		for _, e := range entries {
			action := planned(e.Name)
			r.add(id, KindMCP, e.Name, action, actionMsg(action))
			if action != ActionConflict {
				newOwned = append(newOwned, e.Name) // includes re-adopted entries
			}
		}
		for _, n := range removals {
			if !detected && a.MCPNeedsCLI() {
				// Mirrors the real run: the harness CLI is gone too.
				r.add(id, KindMCP, n, ActionSkipped, msgNotInstalled)
				continue
			}
			r.add(id, KindMCP, n, ActionRemoved, "")
		}
		if !r.opts.DryRun && !slices.Equal(newOwned, owned) {
			r.m.MCP[id] = newOwned
			r.save()
		}
		return
	}

	var written []string
	err = r.backup(a.MCPFiles())
	if err == nil {
		written, err = a.ApplyMCP(entries, owned)
	}
	conflicts, other := splitConflict(err)
	var newOwned []string
	for _, e := range entries {
		n := e.Name
		switch {
		case slices.Contains(conflicts, n) || slices.Contains(plan.Conflicts, n):
			// Foreign, even when a failed write kept the adapter from
			// reporting it: never ours.
			r.add(id, KindMCP, n, ActionConflict, msgConflict)
		case slices.Contains(written, n):
			r.add(id, KindMCP, n, planned(n), "")
			newOwned = append(newOwned, n)
		case slices.Contains(plan.Adopt, n):
			if other != nil {
				// Not sure it moved under our control: try again next time.
				r.add(id, KindMCP, n, ActionError, other.Error())
				continue
			}
			r.add(id, KindMCP, n, ActionAdopted, msgAdopted)
			newOwned = append(newOwned, n)
			if n != gatewayName { // that one was ours all along
				r.m.SetAdopted(id, KindMCP, n, true)
			}
		case other == nil || !slices.Contains(plan.Upsert, n):
			r.add(id, KindMCP, n, ActionUnchanged, "")
			newOwned = append(newOwned, n)
		default:
			r.add(id, KindMCP, n, ActionError, other.Error())
			if slices.Contains(owned, n) {
				newOwned = append(newOwned, n)
			}
		}
	}
	for _, n := range removals {
		switch {
		case other == nil:
			r.add(id, KindMCP, n, ActionRemoved, "")
			r.m.SetAdopted(id, KindMCP, n, false)
		case !detected && errors.Is(other, exec.ErrNotFound):
			// The harness CLI is gone, so nobody can remove the entry for
			// us; stop owning it rather than failing every sync.
			r.add(id, KindMCP, n, ActionSkipped, msgNotInstalled)
		default:
			// Unknown whether this removal went through: keep owning it.
			r.add(id, KindMCP, n, ActionError, other.Error())
			newOwned = append(newOwned, n)
		}
	}
	r.m.MCP[id] = newOwned
	r.save()
}

func actionMsg(action string) string {
	switch action {
	case ActionConflict:
		return msgConflict
	case ActionAdopted:
		return msgAdopted
	}
	return ""
}

func names(entries []protocol.MCPEntry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Name
	}
	return out
}

// dedupeMCP keeps the first entry per name, sorted by name.
func dedupeMCP(entries []protocol.MCPEntry) []protocol.MCPEntry {
	seen := map[string]bool{}
	var out []protocol.MCPEntry
	for _, e := range entries {
		if !seen[e.Name] {
			seen[e.Name] = true
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// splitConflict separates the *ConflictError names from other failures in
// an adapter error.
func splitConflict(err error) (conflicts []string, other error) {
	if err == nil {
		return nil, nil
	}
	parts := []error{err}
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		parts = j.Unwrap()
	}
	var rest []error
	for _, e := range parts {
		var ce *harness.ConflictError
		if errors.As(e, &ce) {
			conflicts = append(conflicts, ce.Names...)
			continue
		}
		rest = append(rest, e)
	}
	return conflicts, errors.Join(rest...)
}

// syncAIProxy sets or removes the AI-proxy settings.
func (r *runner) syncAIProxy(a harness.Adapter, cfg *protocol.AIProxyConfig) {
	id := a.ID()
	managed := r.m.AIProxy[id]
	name := harness.AIProxyItem
	if cfg == nil && !managed {
		return
	}
	if r.opts.DryRun {
		switch {
		case cfg == nil:
			r.add(id, KindAIProxy, name, ActionRemoved, "")
		case managed:
			// A rotated key (or moved hub) differs from what is on disk.
			cur, err := a.CurrentAIProxy()
			switch {
			case err != nil:
				r.add(id, KindAIProxy, name, ActionError, err.Error())
			case cur == nil || *cur != *cfg:
				r.add(id, KindAIProxy, name, ActionUpdated, "")
			default:
				r.add(id, KindAIProxy, name, ActionUnchanged, "")
			}
		default:
			r.add(id, KindAIProxy, name, ActionInstalled, "")
		}
		return
	}
	before := fingerprint(a.AIProxyFiles())
	err := r.backup(a.AIProxyFiles())
	if err == nil {
		err = a.SetAIProxy(cfg)
	}
	var ce *harness.ConflictError
	switch {
	case errors.As(err, &ce):
		r.add(id, KindAIProxy, name, ActionConflict, msgProxy)
		r.m.AIProxy[id] = false
	case err != nil:
		r.add(id, KindAIProxy, name, ActionError, err.Error())
		return
	case cfg == nil:
		r.add(id, KindAIProxy, name, ActionRemoved, "")
		r.m.AIProxy[id] = false
	case !managed:
		r.add(id, KindAIProxy, name, ActionInstalled, "")
		r.m.AIProxy[id] = true
	case !maps.Equal(before, fingerprint(a.AIProxyFiles())):
		r.add(id, KindAIProxy, name, ActionUpdated, "")
	default:
		r.add(id, KindAIProxy, name, ActionUnchanged, "")
	}
	r.save()
}

// fingerprint captures the config files' contents to detect a rewrite.
func fingerprint(files []string) map[string]string {
	out := map[string]string{}
	for _, f := range files {
		if b, err := os.ReadFile(f); err == nil {
			out[f] = string(b)
		}
	}
	return out
}

// backup copies each config file to <file>.peek.bak once, before our
// first write to it. The first backup is the user's original and is never
// overwritten. A file missing at that point is recorded too: there was
// nothing to preserve, and whatever appears later is our own content.
func (r *runner) backup(files []string) error {
	for _, f := range files {
		if slices.Contains(r.m.BackedUp, f) {
			continue
		}
		bak := f + ".peek.bak"
		if !exists(bak) {
			data, err := os.ReadFile(f)
			switch {
			case errors.Is(err, os.ErrNotExist):
			case err != nil:
				return fmt.Errorf("back up %s: %w", f, err)
			default:
				mode := os.FileMode(0o600)
				if st, err := os.Stat(f); err == nil {
					mode = st.Mode().Perm()
				}
				if err := writeFileAtomic(bak, data, mode); err != nil {
					return fmt.Errorf("back up %s: %w", f, err)
				}
			}
		}
		r.m.BackedUp = append(r.m.BackedUp, f)
		r.save()
	}
	return nil
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}
