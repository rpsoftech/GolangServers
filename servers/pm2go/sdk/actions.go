package sdk

import (
	"context"
	"fmt"
	"sync"
)

const (
	maxActions    = 100
	maxActionDesc = 500
	maxActionArgs = 20
)

// ActionFunc runs an action the dashboard called. args is the JSON object the
// caller sent (never nil). The returned value must be JSON-encodable. ctx ends
// when the call times out or the SDK closes.
type ActionFunc func(ctx context.Context, args map[string]any) (any, error)

// Arg describes one argument of an action for the dashboard form. Type is
// "string" (default), "number", "bool" or "json".
type Arg struct {
	Name string `json:"name"`
	Type string `json:"type,omitempty"`
}

type action struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Args        []Arg  `json:"args,omitempty"`
	fn          ActionFunc
}

var actions = struct {
	mu sync.Mutex
	m  map[string]*action
}{m: map[string]*action{}}

// RegisterAction makes fn callable from the pm2go dashboard under name.
// Registering a name again replaces the action. Invalid names (empty or
// longer than 128 bytes) and registrations past 100 actions are ignored.
func RegisterAction(name, description string, fn ActionFunc, args ...Arg) {
	if name == "" || len(name) > maxNameLen || fn == nil {
		return
	}
	if len(description) > maxActionDesc {
		description = description[:maxActionDesc]
	}
	if len(args) > maxActionArgs {
		args = args[:maxActionArgs]
	}
	actions.mu.Lock()
	if _, exists := actions.m[name]; !exists && len(actions.m) >= maxActions {
		actions.mu.Unlock()
		return
	}
	actions.m[name] = &action{Name: name, Description: description, Args: append([]Arg(nil), args...), fn: fn}
	actions.mu.Unlock()
	if c := current(); c != nil {
		c.wakeActions()
	}
}

func actionList() []*action {
	actions.mu.Lock()
	defer actions.mu.Unlock()
	out := make([]*action, 0, len(actions.m))
	for _, a := range actions.m {
		out = append(out, a)
	}
	return out
}

func findAction(name string) *action {
	actions.mu.Lock()
	defer actions.mu.Unlock()
	return actions.m[name]
}

// runAction calls the action and never panics.
func runAction(ctx context.Context, a *action, args map[string]any) (res any, err error) {
	defer func() {
		if r := recover(); r != nil {
			res, err = nil, fmt.Errorf("action panicked: %v", r)
		}
	}()
	if args == nil {
		args = map[string]any{}
	}
	return a.fn(ctx, args)
}
