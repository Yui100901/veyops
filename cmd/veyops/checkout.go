package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"

	"github.com/Yui100901/veyops/internal/gitmetadata"
)

// Invoked from a fresh private directory owned by RepositoryMetadataService.
func checkout(ctx context.Context, args []string) error {
	if (len(args) != 3 && len(args) != 4) || (args[2] != "full" && args[2] != "shallow") || (len(args) == 4 && args[3] != "--credential-file") {
		return errors.New("usage: veyops checkout URL COMMIT shallow|full [--credential-file]")
	}
	remote := gitmetadata.Repository{URL: args[0]}
	if len(args) == 4 {
		data, e := os.ReadFile("credential")
		if e != nil {
			return errors.New("cannot read checkout credential")
		}
		lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
		if len(lines) != 2 || !strings.HasPrefix(lines[0], "username=") || !strings.HasPrefix(lines[1], "password=") {
			return errors.New("invalid checkout credential")
		}
		remote.User = strings.TrimPrefix(lines[0], "username=")
		remote.Password = strings.TrimPrefix(lines[1], "password=")
	}
	result, e := remote.Checkout(ctx, "src", args[1], args[2] == "full")
	if e != nil {
		return errors.New("could not materialize pinned commit")
	}
	return json.NewEncoder(os.Stdout).Encode(result)
}
