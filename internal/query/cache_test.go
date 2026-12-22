package query

import (
	"fmt"
	"testing"
)

func TestParseCacheIsBounded(t *testing.T) {
	c := parseCache{entries: map[string]*Node{}}

	for i := range 2 * parseCacheSize {
		if _, err := c.parse(fmt.Sprintf("name:x%d", i)); err != nil {
			t.Fatal(err)
		}
	}

	if len(c.entries) != parseCacheSize {
		t.Errorf("%d entries, want %d", len(c.entries), parseCacheSize)
	}

	first, _ := c.parse("name:a")
	if second, _ := c.parse("name:a"); second != first {
		t.Error("a repeated query is parsed again")
	}

	if _, err := c.parse("name:"); err == nil || len(c.entries) != parseCacheSize {
		t.Error("a refused query is kept")
	}
}
