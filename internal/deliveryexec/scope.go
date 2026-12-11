package deliveryexec

import (
	"errors"
	"maps"
	"slices"
	"strings"
)

type Sources struct{ RepositoryID, CommitSha string }
type Scope struct {
	Kind, ReleaseNodeID, ServiceID, BuildNodeID  string
	ServerIDs, ArtifactIDs, ArtifactFingerprints []string
	RollbackBaseline                             map[string]string
	Sources                                      []Sources
}
type GateUse struct {
	Approval, Review                             *Scope
	NodeID, ServiceID, BuildNodeID               string
	ServerIDs, ArtifactIDs, ArtifactFingerprints []string
	RollbackBaseline                             map[string]string
	Sources                                      []Sources
}

func same(a, b []string) bool {
	unique := func(s []string) []string { s = slices.Clone(s); slices.Sort(s); return slices.Compact(s) }
	return slices.Equal(unique(a), unique(b))
}
func CheckScope(p GateUse) error {
	if a := p.Approval; a != nil {
		if a.Kind != "RELEASE" || a.ReleaseNodeID != p.NodeID || a.ServiceID != p.ServiceID || !same(a.ServerIDs, p.ServerIDs) || !same(a.ArtifactIDs, p.ArtifactIDs) || !same(a.ArtifactFingerprints, p.ArtifactFingerprints) || !maps.Equal(a.RollbackBaseline, p.RollbackBaseline) {
			return errors.New("发布服务、目标、回滚基线或固定产物超出审批范围")
		}
	}
	if r := p.Review; r != nil {
		keys := func(s []Sources) []string {
			var k []string
			for _, v := range s {
				k = append(k, v.RepositoryID+":"+strings.ToLower(v.CommitSha))
			}
			return k
		}
		if r.Kind != "SOURCE_REVIEW" || r.BuildNodeID != "" && r.BuildNodeID != p.BuildNodeID || len(p.Sources) == 0 || !same(keys(r.Sources), keys(p.Sources)) || len(r.ArtifactIDs) > 0 && !same(r.ArtifactIDs, p.ArtifactIDs) {
			return errors.New("实际使用的源码提交或产物与审核范围不一致")
		}
	}
	return nil
}
