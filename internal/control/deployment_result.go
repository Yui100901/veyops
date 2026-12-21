package control

import (
	"database/sql"
	"errors"

	"github.com/Yui100901/veyops/internal/runledger"
)

// A receipt describes this deployment. "Current" and "latest verified" are
// live target facts, not properties inferred from run order or approval.
type deploymentResult struct {
	Status           string `json:"status"`
	Verification     string `json:"verification"`
	VerificationNode string `json:"verificationNode,omitempty"`
	Applied          bool   `json:"applied"`
	Unknown          bool   `json:"unknown"`
	Changing         bool   `json:"changing"`
	Current          bool   `json:"current"`
	LatestVerified   bool   `json:"latestVerified"`
	CurrentUnknown   bool   `json:"currentUnknown"`
	PreviousVerified string `json:"previousVerified,omitempty"`
	Restores         string `json:"restores,omitempty"`
	RevertedBy       string `json:"revertedBy,omitempty"`
	Recoverable      bool   `json:"recoverable"`
}

func (q *request) deploymentResult(id, status, key, verification string) (*deploymentResult, error) {
	if key == "" {
		return nil, nil
	}
	r, err := runledger.ReadResult(q.Context(), q.db(), id)
	if err != nil {
		return nil, err
	}
	state, err := runledger.Read(q.Context(), q.db(), key)
	if err != nil {
		return nil, err
	}
	v := &deploymentResult{Status: status, Verification: "UNCONFIGURED", VerificationNode: verification,
		Changing: state.Owner != "", Current: !state.Unknown && state.Applied == id && state.Owner == "",
		LatestVerified: state.Verified == id, CurrentUnknown: state.Unknown || state.Applied == ""}
	if verification != "" {
		v.Verification = "PENDING"
		if terminalTask(status) {
			v.Verification = "NOT_RUN"
		}
	}
	if r.Key != "" && r.Key == key {
		v.Verification, v.VerificationNode = r.Verification, r.VerificationNode
		v.Applied, v.Unknown = r.Applied, r.Unknown
		v.PreviousVerified, v.Restores, v.RevertedBy = r.PreviousVerified, r.Restores, r.RevertedBy
	} else if state.Applied == id && !state.Unknown {
		v.Applied = true
	}
	// This offers a lookup only. The version picker must still authorize and
	// verify the precise instances before the ordinary preview/approval flow.
	v.Recoverable = v.Current && state.Verified != "" && state.Verified != id
	return v, nil
}

func (q *request) approvalResult(r releaseRequest) (*deploymentResult, error) {
	if r.Status != "EXECUTED" || r.RunID == "" {
		return nil, nil
	}
	var status, raw string
	err := q.row("select status,inputs_json from execution_flow_runs where id=? and project_id=? and execution_server_id=? and flow_id=? and deleted_at is null", r.RunID, r.ProjectID, r.ServerID, r.FlowID).Scan(&status, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	snap, err := parseObject(raw)
	if err != nil {
		return nil, err
	}
	f := obj(snap["deploymentFence"])
	if f["approval"] != r.ID || snap["resourceEnvironmentId"] != r.EnvironmentID {
		return nil, nil
	}
	return q.deploymentResult(r.RunID, status, field(f, "key"), field(f, "verification"))
}
