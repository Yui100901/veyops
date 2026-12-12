package bootstrap

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/Yui100901/veyops/internal/rundecision"
)

func ApplyDecision(ctx context.Context, in io.Reader, out io.Writer) error {
	var request rundecision.Request
	if err := json.NewDecoder(io.LimitReader(in, 16<<10)).Decode(&request); err != nil {
		return errors.New("操作请求无效")
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	db, err := database(ctx, false)
	if err != nil {
		return err
	}
	defer db.Close()
	result, err := rundecision.Apply(ctx, db, request)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(result)
}
