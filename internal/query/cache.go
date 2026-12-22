package query

import "sync"

const parseCacheSize = 64

// parsed holds recent trees by input, since a list is polled with one query.
// A tree is never changed once parsed, so callers may share it.
var parsed = parseCache{entries: make(map[string]*Node, parseCacheSize)}

type parseCache struct {
	mu      sync.RWMutex
	entries map[string]*Node
}

func (c *parseCache) parse(input string) (*Node, error) {
	c.mu.RLock()
	node, ok := c.entries[input]
	c.mu.RUnlock()

	if ok {
		return node, nil
	}

	node, err := Parse(input)
	if err != nil {
		return nil, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if len(c.entries) >= parseCacheSize {
		// Evict one random entry.
		for key := range c.entries {
			delete(c.entries, key)

			break
		}
	}

	c.entries[input] = node

	return node, nil
}
