package bootstrap

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/Yui100901/veyops/internal/agentreceipt"
)

func ToolReceipt(ctx context.Context, in io.Reader, out io.Writer) error {
	var p agentreceipt.Call
	if err := json.NewDecoder(io.LimitReader(in, 1<<20)).Decode(&p); err != nil {
		return errors.New("invalid tool receipt")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	db, e := database(ctx, false)
	if e != nil {
		return e
	}
	defer db.Close()
	r, e := agentreceipt.Apply(ctx, db, p)
	if e != nil {
		return e
	}
	return json.NewEncoder(out).Encode(r)
}
