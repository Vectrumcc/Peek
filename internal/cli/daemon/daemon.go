// Package daemon keeps a device in sync: it listens for the hub's SSE
// push, syncs on change and periodically, and self-updates.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"sort"
	"strings"
	"time"

	"github.com/johannSo/ai-head/internal/cli/hubclient"
	"github.com/johannSo/ai-head/internal/protocol"
)

// ErrUpdated is returned by Run after the binary was replaced; the caller
// exits 0 so the service manager restarts the new version.
var ErrUpdated = errors.New("binary updated")

// Outcome is the result of one sync.
type Outcome struct {
	Report protocol.SyncReport
	// Latest is the hub's LatestCLIVersion as seen by that sync ("" unknown).
	Latest string
}

// Options configure Run. Zero timings take the production defaults.
type Options struct {
	// Events streams hub events (*hubclient.Client.Events).
	Events func(ctx context.Context, onEvent func(name string)) error
	// Sync runs one sync.
	Sync func(ctx context.Context) (Outcome, error)
	// Update replaces the binary when latest is newer; true means it did.
	// Optional.
	Update func(ctx context.Context, latest string) (bool, error)
	// Logf logs one line; default discards.
	Logf func(format string, args ...any)

	Debounce    time.Duration // coalesce state-changed events; default 2s
	PollEvery   time.Duration // periodic sync; default 5m
	MinBackoff  time.Duration // first reconnect delay; default 1s
	MaxBackoff  time.Duration // default 60s
	StableAfter time.Duration // connection length that resets the backoff; default 30s
	// Jitter randomises a reconnect delay; default ±20%.
	Jitter func(time.Duration) time.Duration
}

func (o *Options) defaults() {
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&o.Debounce, 2*time.Second)
	def(&o.PollEvery, 5*time.Minute)
	def(&o.MinBackoff, time.Second)
	def(&o.MaxBackoff, time.Minute)
	def(&o.StableAfter, 30*time.Second)
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	if o.Jitter == nil {
		o.Jitter = func(d time.Duration) time.Duration {
			return time.Duration(float64(d) * (0.8 + 0.4*rand.Float64()))
		}
	}
}

// Run syncs immediately, then on every state-changed event (debounced) and
// every PollEvery, until ctx ends (nil), the device token is rejected
// (hubclient.ErrUnauthorized) or the binary was updated (ErrUpdated).
func Run(ctx context.Context, o Options) error {
	o.defaults()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	trigger := make(chan struct{}, 1)
	fatal := make(chan error, 1)
	go o.listen(ctx, trigger, fatal)

	poll := time.NewTicker(o.PollEvery)
	defer poll.Stop()
	var timer *time.Timer
	var debounce <-chan time.Time
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()

	if err := o.syncOnce(ctx); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-fatal:
			return err
		case <-trigger:
			if timer == nil {
				timer = time.NewTimer(o.Debounce)
				debounce = timer.C
			}
		case <-debounce:
			timer, debounce = nil, nil
			if err := o.syncOnce(ctx); err != nil {
				return err
			}
		case <-poll.C:
			if err := o.syncOnce(ctx); err != nil {
				return err
			}
		}
	}
}

// listen keeps the event stream connected, reconnecting with backoff.
func (o *Options) listen(ctx context.Context, trigger chan<- struct{}, fatal chan<- error) {
	signal := func() {
		select {
		case trigger <- struct{}{}:
		default:
		}
	}
	backoff := o.MinBackoff
	resync := false // events may have been missed while disconnected
	for ctx.Err() == nil {
		started := time.Now()
		err := o.Events(ctx, func(name string) {
			if name == "state-changed" || resync {
				resync = false
				signal()
			}
		})
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, hubclient.ErrUnauthorized) {
			fatal <- err
			return
		}
		resync = true
		if time.Since(started) > o.StableAfter {
			backoff = o.MinBackoff
		}
		wait := o.Jitter(backoff)
		o.Logf("event stream ended (%v); reconnecting in %s", describe(err), wait.Round(time.Millisecond))
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		backoff = min(backoff*2, o.MaxBackoff)
	}
}

func describe(err error) string {
	if err == nil || errors.Is(err, io.EOF) {
		return "closed by hub"
	}
	return err.Error()
}

// syncOnce runs one sync and the self-update check. Only fatal conditions
// are returned; ordinary failures are logged.
func (o *Options) syncOnce(ctx context.Context) error {
	out, err := o.Sync(ctx)
	if ctx.Err() != nil {
		return nil
	}
	if errors.Is(err, hubclient.ErrUnauthorized) {
		return err
	}
	o.logSync(out.Report, err)
	if err == nil && o.Update != nil && out.Latest != "" {
		updated, uerr := o.Update(ctx, out.Latest)
		switch {
		case uerr != nil:
			if errors.Is(uerr, hubclient.ErrUnauthorized) || ctx.Err() != nil {
				return nil
			}
			o.Logf("self-update to %s failed: %v", out.Latest, uerr)
		case updated:
			o.Logf("updated to %s; exiting so the service restarts", out.Latest)
			return ErrUpdated
		}
	}
	return nil
}

func (o *Options) logSync(rep protocol.SyncReport, err error) {
	counts := map[string]int{}
	for _, r := range rep.Results {
		counts[r.Action]++
		if r.Action == "error" || r.Action == "conflict" {
			o.Logf("%s: %s %s %s: %s", r.Action, r.Harness, r.Kind, r.Name, oneLine(r.Message))
		}
	}
	var parts []string
	for a, n := range counts {
		parts = append(parts, fmt.Sprintf("%d %s", n, a))
	}
	sort.Strings(parts)
	summary := "no items"
	if len(parts) > 0 {
		summary = strings.Join(parts, ", ")
	}
	if err != nil {
		o.Logf("sync failed: %v (%s)", err, summary)
		return
	}
	o.Logf("sync ok: %s", summary)
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
