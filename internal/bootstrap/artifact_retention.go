package bootstrap

import (
	"context"
	"encoding/json"
	"github.com/Yui100901/veyops/internal/artifactretention"
	"io"
	"time"
)

func ArtifactRetention(ctx context.Context, in io.Reader, out io.Writer) error {
	var p artifactretention.Request
	if err := json.NewDecoder(io.LimitReader(in, 4096)).Decode(&p); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	db, err := database(ctx, true)
	if err != nil {
		return err
	}
	defer db.Close()
	page, err := artifactretention.Select(ctx, db, p)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(page)
}
