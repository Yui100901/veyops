package bootstrap

import (
	"context"
	"encoding/json"
	"io"
	"time"

	"github.com/Yui100901/veyops/internal/releasejournal"
)

func ReleaseJournal(ctx context.Context, in io.Reader, out io.Writer) error {
	var req releasejournal.Request
	if err := json.NewDecoder(io.LimitReader(in, 16<<20)).Decode(&req); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	db, err := database(ctx, false)
	if err != nil {
		return err
	}
	defer db.Close()
	result, err := releasejournal.Apply(ctx, db, req)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(result)
}
