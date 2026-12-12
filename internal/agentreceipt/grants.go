package agentreceipt

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json/v2"
	"slices"

	"github.com/Yui100901/veyops/internal/agentpolicy"
)

// historyAccess hashes JSON.stringify([actor,role,policies]). The API supplies only
// its locale sort order. The complete set of policy values comes from this transaction.
func currentGrants(ctx context.Context, tx *sql.Tx, p Call, project string) (bool, error) {
	write := agentpolicy.IsWrite(p.Tool)
	if write && (p.Mode == "READ_ONLY" || p.Role == "VIEWER") {
		return false, nil
	}
	rows, err := tx.QueryContext(ctx, "select scope_key,mode,scope_json from ai_permission_policies")
	if err != nil {
		return false, err
	}
	defer rows.Close()
	policies := map[string][3]string{}
	for rows.Next() {
		var row [3]string
		if err = rows.Scan(&row[0], &row[1], &row[2]); err != nil {
			return false, err
		}
		if p.Tool != "" && (row[0] == "system" || project != "" && row[0] == "project:"+project) {
			var scope struct {
				ProjectIDs     []string `json:"projectIds"`
				AllowedActions []string `json:"allowedActions"`
				DeniedActions  []string `json:"deniedActions"`
			}
			if err = json.Unmarshal([]byte(row[2]), &scope); err != nil {
				return false, err
			}
			if slices.Contains(scope.DeniedActions, p.Tool) || project != "" && scope.ProjectIDs != nil && !slices.Contains(scope.ProjectIDs, project) {
				return false, nil
			}
			if write && (row[1] == "READ_ONLY" || scope.AllowedActions != nil && !slices.Contains(scope.AllowedActions, p.Tool)) {
				return false, nil
			}
		}
		policies[row[0]] = row
	}
	if err = rows.Err(); err != nil {
		return false, err
	}
	if len(policies) != len(p.PolicyOrder) {
		return false, nil
	}
	ordered := make([][3]string, 0, len(policies))
	for _, scope := range p.PolicyOrder {
		row, ok := policies[scope]
		if !ok {
			return false, nil
		}
		ordered = append(ordered, row)
		delete(policies, scope)
	}
	encoded, err := json.Marshal([]any{p.Actor, p.Role, ordered})
	if err != nil {
		return false, err
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]) == p.Access, nil
}
