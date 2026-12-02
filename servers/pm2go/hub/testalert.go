package hub

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// hub returns the hub_name prefix text ("" when none).
func (d *Dispatcher) hub() string {
	if d.hubName == nil {
		return ""
	}
	return d.hubName()
}

// hubPrefix is the visible "[name] " prefix of a notification, "" without a hub name.
func hubPrefix(m Message) string {
	if m.Hub == "" {
		return ""
	}
	return "[" + m.Hub + "] "
}

// SetHubName installs the function that supplies the hub_name prefix.
func (d *Dispatcher) SetHubName(f func() string) { d.hubName = f }

// testDest sends one test notification to x through the real channel code, with
// no queue, no retries and no quiet hours. The dashboard "Send test" button and
// `pm2go hub test-alert` both use it.
func (d *Dispatcher) testDest(ctx context.Context, x Destination, level string) error {
	ch := x.build(d.opts())
	if ch == nil {
		return errors.New("destination cannot be built (incomplete settings)")
	}
	err := ch.Send(ctx, Message{State: StateTest, Level: level, Rule: "Test message from pm2go", Server: "hub",
		Detail: "If you can read this, alerts to this destination work.", Time: time.Now(), Hub: d.hub()})
	if err != nil {
		err = errors.New(redactAll(err.Error(), x.secrets()...))
		d.record(0, x, DeliveryFailed, 1, err.Error())
		return err
	}
	d.record(0, x, DeliveryOK, 1, "")
	return nil
}

// TestResult is the outcome of one test delivery.
type TestResult struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// TestAll sends a test notification of the given level to the destination with
// id, or to every enabled destination when id is empty. Minimum levels and quiet
// hours do not apply to a test.
func (d *Dispatcher) TestAll(ctx context.Context, level, id string) ([]TestResult, error) {
	if level == "" {
		level = "info"
	}
	if _, ok := levelRank[level]; !ok {
		return nil, fmt.Errorf("unknown level %q (use info, warning or critical)", level)
	}
	var list []Destination
	if id != "" {
		x, ok := d.Get(id)
		if !ok {
			return nil, errNoDestination
		}
		list = []Destination{x}
	} else {
		for _, x := range d.List() {
			if x.Enabled {
				list = append(list, x)
			}
		}
	}
	out := make([]TestResult, 0, len(list))
	for _, x := range list {
		// List() hides secrets; Get() returns the full destination used for sending.
		full, ok := d.Get(x.ID)
		if !ok {
			continue
		}
		r := TestResult{ID: full.ID, Name: full.Name, Kind: full.Kind, OK: true}
		if err := d.testDest(ctx, full, level); err != nil {
			r.OK, r.Error = false, err.Error()
		}
		out = append(out, r)
	}
	return out, nil
}

// runTestAlert implements `pm2go hub test-alert [--level L] [--channel ID]`.
func runTestAlert(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("hub test-alert", flag.ContinueOnError)
	level := fs.String("level", "info", "level of the test message: info, warning or critical")
	channel := fs.String("channel", "", "destination id to test (default: every enabled destination)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	home := Home()
	if _, err := os.Stat(filepath.Join(home, "hub.db")); err != nil {
		return fmt.Errorf("no hub database in %s: run this on the hub host (PMGO_HUB_HOME selects the directory)", home)
	}
	store, err := OpenStore(home)
	if err != nil {
		return err
	}
	defer store.Close()
	d := NewDispatcher(store)
	d.SetHubName(func() string { return LoadOpsSettings(store).EffectiveHubName() })
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := d.TestAll(ctx, *level, *channel)
	if err != nil {
		return err
	}
	if len(res) == 0 {
		return errors.New("no enabled alert destination: add one in the dashboard under Channels")
	}
	failed := 0
	for _, r := range res {
		if r.OK {
			fmt.Fprintf(stdout, "ok      %s (%s, %s)\n", r.Name, r.Kind, r.ID)
		} else {
			failed++
			fmt.Fprintf(stdout, "FAILED  %s (%s, %s): %s\n", r.Name, r.Kind, r.ID, r.Error)
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d deliveries failed", failed, len(res))
	}
	return nil
}
