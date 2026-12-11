package flowruntime

import "slices"

type targetResult struct {
	ServerID, DeploymentID, Status, ArtifactInstanceID string
	ConsumedArtifacts                                  []struct{ ArtifactID string }
}
type releaseResult struct {
	ServiceID, Status, HealthStatus string
	Targets                         []targetResult
}
type Finish struct {
	ServiceID              string
	ServerIDs, ArtifactIDs []string
	Result                 releaseResult
	Health                 *releaseResult
}

func sameIDs(a, b []string) bool {
	sorted := func(ids []string) []string { v := slices.Clone(ids); slices.Sort(v); return slices.Compact(v) }
	return slices.Equal(sorted(a), sorted(b))
}

// Keep each receipt bound to the actual host and activated deployment, including
// when two servers report identical image digests for the same service.
func verifyFinish(f Finish) string {
	if f.ServiceID == "" || f.Result.ServiceID != f.ServiceID || f.Result.Status != "SUCCESS" || len(f.ArtifactIDs) == 0 || len(f.ServerIDs) == 0 {
		return "RELEASE"
	}
	deployed := map[string]string{}
	for _, t := range f.Result.Targets {
		if t.Status != "SUCCESS" || t.DeploymentID == "" || !slices.Contains(f.ServerIDs, t.ServerID) || deployed[t.ServerID] != "" || !slices.Contains(f.ArtifactIDs, t.ArtifactInstanceID) {
			return "RELEASE"
		}
		consumed := []string{t.ArtifactInstanceID}
		if t.ConsumedArtifacts != nil {
			consumed = nil
			for _, a := range t.ConsumedArtifacts {
				consumed = append(consumed, a.ArtifactID)
			}
		}
		if !sameIDs(consumed, f.ArtifactIDs) {
			return "RELEASE"
		}
		deployed[t.ServerID] = t.DeploymentID
	}
	if len(deployed) != len(f.ServerIDs) {
		return "RELEASE"
	}
	if h := f.Health; h != nil {
		if h.HealthStatus != "HEALTHY" || h.ServiceID != f.ServiceID || len(h.Targets) != len(deployed) {
			return "HEALTH"
		}
		for _, t := range h.Targets {
			if t.DeploymentID == "" || deployed[t.ServerID] != t.DeploymentID {
				return "HEALTH"
			}
			delete(deployed, t.ServerID)
		}
	}
	return "OK"
}
