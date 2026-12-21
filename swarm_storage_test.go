package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/docker/docker/api/types/swarm"
)

func TestSwarmStorage(t *testing.T) {
	root := t.TempDir()
	resolve := func(id string, err error) string {
		dir, e := swarmStorage(
			t.Context(),
			root,
			func(context.Context) (swarm.Swarm, error) { return swarm.Swarm{ID: id}, err },
		)
		if (e != nil) != (err != nil || id == "") {
			t.Fatalf("id %q: %v", id, e)
		}
		return dir
	}
	if resolve("", nil) != "" || resolve("a", context.DeadlineExceeded) != "" {
		t.Fatal("unverified storage")
	}
	a := resolve("a", nil)
	for _, name := range []string{"snapshot.json", "cetacean.db"} {
		for _, dir := range []string{root, a} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(dir), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := os.Stat(filepath.Join(resolve("b", nil), name)); !os.IsNotExist(err) {
			t.Fatal("foreign state visible")
		}
		for _, dir := range []string{root, resolve("a", nil)} {
			if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != dir {
				t.Fatal("state lost")
			}
		}
	}
}

func TestManagerRescheduleHistory(t *testing.T) {
	original := t.TempDir()
	for i, dir := range []string{original, t.TempDir(), original} {
		path, err := swarmStorage(
			t.Context(),
			dir,
			func(context.Context) (swarm.Swarm, error) { return swarm.Swarm{ID: "same"}, nil },
		)
		if err != nil {
			t.Fatal(err)
		}
		db, err := openTimeline(t.Context(), filepath.Join(path, "cetacean.db"))
		if err != nil {
			t.Fatal(err)
		}
		_, seen, err := db.LastSeen(t.Context())
		if err != nil || seen != (i == 2) {
			t.Fatalf("transition %d: seen=%v err=%v", i, seen, err)
		}
		if i == 0 {
			if err := db.OpenCoverage(t.Context(), time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
