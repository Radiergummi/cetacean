package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/docker/docker/api/types/swarm"
)

// Swarm data follows the cluster across managers. Legacy files directly
// under root have no verifiable origin and are deliberately left untouched.
func swarmStorage(
	ctx context.Context,
	root string,
	inspect func(context.Context) (swarm.Swarm, error),
) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, dockerProbeTimeout)
	defer cancel()
	cluster, err := inspect(ctx)
	if err != nil {
		return "", err
	}
	if cluster.ID == "" || strings.ContainsAny(cluster.ID, `/\`) {
		return "", errors.New("invalid Swarm ID")
	}
	dir := filepath.Join(root, "swarm-"+cluster.ID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	return dir, nil
}
