package bootstrap

import (
	"context"
	"encoding/json"
	"io"
	"time"

	"github.com/Yui100901/veyops/internal/buildargs"
)

func BuildArgs(ctx context.Context, in io.Reader, out io.Writer) error {
	var req buildargs.Request
	if err := json.NewDecoder(io.LimitReader(in, 128<<10)).Decode(&req); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	db, err := database(ctx, true)
	if err != nil {
		return err
	}
	defer db.Close()
	result, err := buildargs.Resolve(ctx, db, req)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(result)
}
