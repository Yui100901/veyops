package flowruntime

import (
	"fmt"
	"strings"

	"github.com/Yui100901/veyops/internal/serverqueue"
)

// The caller already holds the run lock. Lock the host shared by both queues,
// then check FIFO position and actual free slots when writing the admission.
func admit(tx transaction, dialect string) (bool, error) {
	where := func(q string) string {
		if dialect == "postgres" {
			i := 0
			var b strings.Builder
			for _, c := range q {
				if c == '?' {
					i++
					fmt.Fprintf(&b, "$%d", i)
				} else {
					b.WriteRune(c)
				}
			}
			return b.String()
		}
		return q
	}
	n, err := tx(command{where("UPDATE servers SET id=id WHERE id=?"), []string{"host"}})
	if err != nil || n == 0 {
		return false, err
	}
	queue := strings.ReplaceAll(serverqueue.Waiting, "$1", "?")
	n, err = tx(command{where(`UPDATE execution_flow_runs SET execution_admitted_at=?
WHERE id=? AND execution_server_id=? AND status='QUEUED' AND execution_admitted_at IS NULL
AND id=(SELECT id FROM (` + queue + `) w WHERE server_id=? ORDER BY queued_at,id LIMIT 1)
AND (SELECT COUNT(*) FROM (` + serverqueue.Occupying + `) a WHERE server_id=?) < ?`), []string{"at", "id", "host", "at", "host", "host", "limit"}})
	return n == 1, err
}
