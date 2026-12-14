package hookconfig

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Hook is one hook handler Semantica owns.
type Hook struct {
	Event   string
	Matcher string // nested layout only; empty matches every tool
	Command string
	Timeout int // seconds; zero leaves the agent's default
}

// Layout describes how an agent arranges handlers in its hooks file.
type Layout struct {
	// Nested is hooks.<event>[] = {matcher, hooks: [handler]} (Claude Code,
	// Codex). Otherwise hooks.<event>[] = handler (Copilot CLI).
	Nested bool
	// CommandKey and TimeoutKey name the handler's command and timeout fields.
	CommandKey string
	TimeoutKey string
	// Version, when set, is written as the top-level "version" if absent.
	Version int
}

// State is how a file's Semantica hooks compare with the wanted set.
type State int

const (
	Missing   State = iota // no Semantica hooks
	Outdated               // some Semantica hooks, but not exactly the wanted set
	Installed              // exactly the wanted set
)

// owned reports whether a handler belongs to Semantica.
func owned(h *Object, l Layout, marker string) bool {
	return strings.Contains(stringField(h, l.CommandKey), marker)
}

// ownedHooks lists Semantica's handlers in doc.
func ownedHooks(doc *Object, l Layout, marker string) ([]Hook, error) {
	events, err := hooksObject(doc)
	if err != nil || events == nil {
		return nil, err
	}
	var out []Hook
	for _, ev := range events.Keys() {
		raw, _ := events.Get(ev)
		entries, err := arrayOf(raw)
		if err != nil {
			return nil, fmt.Errorf("hooks.%s: %w", ev, err)
		}
		for _, e := range entries {
			if !l.Nested {
				if owned(e, l, marker) {
					out = append(out, hookFrom(ev, "", e, l))
				}
				continue
			}
			handlers, err := groupHandlers(e)
			if err != nil {
				return nil, fmt.Errorf("hooks.%s: %w", ev, err)
			}
			for _, h := range handlers {
				if owned(h, l, marker) {
					out = append(out, hookFrom(ev, stringField(e, "matcher"), h, l))
				}
			}
		}
	}
	return out, nil
}

func hookFrom(event, matcher string, h *Object, l Layout) Hook {
	hook := Hook{Event: event, Matcher: matcher, Command: stringField(h, l.CommandKey)}
	if raw, ok := h.Get(l.TimeoutKey); ok {
		_ = json.Unmarshal(raw, &hook.Timeout)
	}
	return hook
}

func hooksObject(doc *Object) (*Object, error) {
	raw, ok := doc.Get("hooks")
	if !ok || string(raw) == "null" {
		return nil, nil
	}
	events := &Object{}
	if err := json.Unmarshal(raw, events); err != nil {
		return nil, fmt.Errorf("hooks: %w", err)
	}
	return events, nil
}

func groupHandlers(group *Object) ([]*Object, error) {
	raw, _ := group.Get("hooks")
	return arrayOf(raw)
}

// sameSet reports whether a and b hold the same hooks in any order.
func sameSet(a, b []Hook) bool {
	if len(a) != len(b) {
		return false
	}
	key := func(h Hook) string {
		return fmt.Sprintf("%s\x00%s\x00%s\x00%d", h.Event, h.Matcher, h.Command, h.Timeout)
	}
	ka := make([]string, len(a))
	kb := make([]string, len(b))
	for i := range a {
		ka[i], kb[i] = key(a[i]), key(b[i])
	}
	slices.Sort(ka)
	slices.Sort(kb)
	return slices.Equal(ka, kb)
}

// Compare reports how the Semantica hooks in data compare with want.
func Compare(data []byte, l Layout, marker string, want []Hook) (State, error) {
	doc, err := parse(data)
	if err != nil {
		return Missing, err
	}
	have, err := ownedHooks(doc, l, marker)
	if err != nil {
		return Missing, err
	}
	switch {
	case len(have) == 0:
		return Missing, nil
	case sameSet(have, want):
		return Installed, nil
	default:
		return Outdated, nil
	}
}

// Apply returns data with Semantica's hooks replaced by want. It returns
// nil when data already holds exactly want.
func Apply(data []byte, l Layout, marker string, want []Hook) ([]byte, error) {
	doc, err := parse(data)
	if err != nil {
		return nil, err
	}
	have, err := ownedHooks(doc, l, marker)
	if err != nil {
		return nil, err
	}
	if len(data) > 0 && sameSet(have, want) {
		return nil, nil
	}
	if _, err := strip(doc, l, marker); err != nil {
		return nil, err
	}
	if err := add(doc, l, want); err != nil {
		return nil, err
	}
	return render(doc)
}

// Remove returns data without Semantica's hooks, or nil when it has none.
// empty is true when nothing but the layout's scaffolding is left.
func Remove(data []byte, l Layout, marker string) (out []byte, empty bool, err error) {
	doc, err := parse(data)
	if err != nil {
		return nil, false, err
	}
	changed, err := strip(doc, l, marker)
	if err != nil || !changed {
		return nil, false, err
	}
	if events, _ := hooksObject(doc); events != nil && events.Len() == 0 {
		doc.Delete("hooks")
	}
	rest := doc.Len()
	if _, ok := doc.Get("version"); ok && l.Version != 0 {
		rest--
	}
	out, err = render(doc)
	return out, rest == 0, err
}

// strip removes Semantica's handlers and any group or event left empty.
func strip(doc *Object, l Layout, marker string) (bool, error) {
	events, err := hooksObject(doc)
	if err != nil || events == nil {
		return false, err
	}
	changed := false
	for _, ev := range events.Keys() {
		raw, _ := events.Get(ev)
		entries, err := arrayOf(raw)
		if err != nil {
			return false, fmt.Errorf("hooks.%s: %w", ev, err)
		}
		var kept []*Object
		edited := false // a kept group lost some of its handlers
		for _, e := range entries {
			if !l.Nested {
				if owned(e, l, marker) {
					changed = true
					continue
				}
				kept = append(kept, e)
				continue
			}
			handlers, err := groupHandlers(e)
			if err != nil {
				return false, fmt.Errorf("hooks.%s: %w", ev, err)
			}
			var keptHandlers []*Object
			for _, h := range handlers {
				if owned(h, l, marker) {
					changed = true
					continue
				}
				keptHandlers = append(keptHandlers, h)
			}
			if len(keptHandlers) == len(handlers) {
				kept = append(kept, e)
				continue
			}
			if len(keptHandlers) == 0 {
				continue
			}
			arr, err := rawArray(keptHandlers)
			if err != nil {
				return false, err
			}
			e.Set("hooks", arr)
			kept = append(kept, e)
			edited = true
		}
		if len(kept) == len(entries) && !edited {
			continue
		}
		if len(kept) == 0 {
			events.Delete(ev)
			continue
		}
		arr, err := rawArray(kept)
		if err != nil {
			return false, err
		}
		events.Set(ev, arr)
	}
	if !changed {
		return false, nil
	}
	raw, err := encode(events)
	if err != nil {
		return false, err
	}
	doc.Set("hooks", raw)
	return true, nil
}

// add appends want to the hooks object.
func add(doc *Object, l Layout, want []Hook) error {
	if l.Version != 0 {
		if _, ok := doc.Get("version"); !ok {
			v, _ := encode(l.Version)
			doc.Set("version", v)
		}
	}
	events, err := hooksObject(doc)
	if err != nil {
		return err
	}
	if events == nil {
		events = &Object{}
	}
	for _, h := range want {
		handler := &Object{}
		t, _ := encode("command")
		handler.Set("type", t)
		c, err := encode(h.Command)
		if err != nil {
			return err
		}
		handler.Set(l.CommandKey, c)
		if h.Timeout > 0 {
			tv, _ := encode(h.Timeout)
			handler.Set(l.TimeoutKey, tv)
		}
		entry := handler
		if l.Nested {
			entry = &Object{}
			if h.Matcher != "" {
				m, _ := encode(h.Matcher)
				entry.Set("matcher", m)
			}
			arr, err := rawArray([]*Object{handler})
			if err != nil {
				return err
			}
			entry.Set("hooks", arr)
		}
		raw, _ := events.Get(h.Event)
		entries, err := arrayOf(raw)
		if err != nil {
			return fmt.Errorf("hooks.%s: %w", h.Event, err)
		}
		arr, err := rawArray(append(entries, entry))
		if err != nil {
			return err
		}
		events.Set(h.Event, arr)
	}
	raw, err := encode(events)
	if err != nil {
		return err
	}
	doc.Set("hooks", raw)
	return nil
}
