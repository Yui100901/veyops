package main

import (
	"context"
	"encoding/json"
	"github.com/Yui100901/veyops/internal/addressprobe"
	"io"
	"os"
)

func probeAddress(ctx context.Context) error {
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, 2049))
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(addressprobe.Check(ctx, string(raw)))
}
