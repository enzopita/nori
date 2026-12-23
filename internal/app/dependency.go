package app

import (
	"maps"
	"slices"
	"strings"
)

// CircleError means that apps depend on each other, so that none of them could be the
// first one to start.
type CircleError struct {
	// Apps are the names, each one before an app that it depends on. The last one is the
	// first one again.
	Apps []string
}

func (e CircleError) Error() string {
	return "these apps would wait for each other: " + strings.Join(e.Apps, ", ")
}

// InOrder returns the names of apps, each one after all the ones that it depends on, or
// a CircleError. It gets what each app depends on, by its name. A dependency that is not
// one of the apps does not count. The same apps always have the same order.
func InOrder(needs map[string][]string) ([]string, error) {
	order, done := make([]string, 0, len(needs)), map[string]bool{}
	var trail []string // from an app to the one that is visited, through what each one needs
	var visit func(name string) error
	visit = func(name string) error {
		if start := slices.Index(trail, name); start >= 0 {
			return CircleError{append(slices.Clone(trail[start:]), name)}
		}
		needed, exists := needs[name]
		if done[name] || !exists {
			return nil
		}
		trail = append(trail, name)
		for _, other := range slices.Sorted(slices.Values(needed)) {
			if err := visit(other); err != nil {
				return err
			}
		}
		trail = trail[:len(trail)-1]
		done[name] = true
		order = append(order, name)
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(needs)) {
		if err := visit(name); err != nil {
			return nil, err
		}
	}
	return order, nil
}
