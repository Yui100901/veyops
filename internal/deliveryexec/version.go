package deliveryexec

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
)

var (
	deployRoot  = regexp.MustCompile(`^/(opt|srv|home|tmp|var/www)/[a-zA-Z0-9_./-]+$`)
	projectRoot = regexp.MustCompile(`^~?/[^\x00-\x1f\x7f]+/[a-z0-9][a-z0-9-]{0,62}/\.deployments/[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$`)
	engineName  = regexp.MustCompile(`^[a-zA-Z0-9:_-]{1,180}$`)
)

// ReleaseRoot accepts only dedicated deployment directories. In particular,
// neither cleaning ".." nor removing a final dot may turn a path into a root.
func ReleaseRoot(s string) string {
	if s == "" || slices.Contains(strings.Split(s, "/"), "..") {
		return ""
	}
	if projectRoot.MatchString(s) && path.Clean(s) == s {
		return s
	}
	if !deployRoot.MatchString(s) || !deployRoot.MatchString(path.Clean(s)) {
		return ""
	}
	return path.Clean(s)
}

func ComposeProject(project, service, root string) string {
	root = ReleaseRoot(root)
	if root == "" {
		return ""
	}
	raw, err := ProfileJSON([]string{project, service, root})
	if err != nil {
		return ""
	}
	return fmt.Sprintf("veyops-%x", sha256.Sum256(raw))[:31]
}

type ReleaseSnapshot struct {
	ProjectID, ServiceID, EnvironmentID, ReleaseKey string
	Definition                                      struct{ ArtifactType, DeployPath string }
	GraphDeployment                                 *struct{ Method, ComposeProject string }
}
type ImagePin struct{ ImageReference, ImageID string }
type RuntimePin struct{ Service, ImageID, Platform string }
type ComposeVersion struct {
	ImagePin
	ComposeProject, DockerEngineID string
	Images                         []ImagePin
	RuntimeImages                  []RuntimePin
}
type VersionProof struct {
	Root, Owner, FileID string
	Runtime             RuntimeRequest
	HostFingerprint     string
	Pins                []ImagePin
	Services            []RuntimePin
}

func (v VersionProof) Expected() string {
	if v.FileID != "" {
		return "releases/" + v.FileID
	}
	var ids []string
	for _, s := range v.Services {
		if !slices.Contains(ids, s.ImageID) {
			ids = append(ids, s.ImageID)
		}
	}
	if len(ids) == 0 {
		ids = v.Runtime.Expected
	}
	return strings.Join(ids, ", ")
}

// A named container is usable only after the caller has proved that both
// the release location and the monitor are unique on this service and host.
func NamedContainerProof(name, engine, fingerprint, id, platform string) VersionProof {
	if !runtimeName.MatchString(name) || !engineName.MatchString(engine) || fingerprint == "" || !imageDigest.MatchString(id) || platform != "" && !runtimePlatform.MatchString(platform) {
		return VersionProof{}
	}
	return VersionProof{HostFingerprint: fingerprint, Runtime: RuntimeRequest{Project: name, EngineID: engine, Standalone: true, Expected: []string{id}}, Services: []RuntimePin{{Service: name, ImageID: id, Platform: platform}}}
}

func RecordedVersion(project, service, environment, root, snapshot, compose string) VersionProof {
	root = ReleaseRoot(root)
	var s ReleaseSnapshot
	if root == "" || len(service) < 8 || len(environment) < 8 || json.Unmarshal([]byte(snapshot), &s) != nil || s.ProjectID != project || s.ServiceID != service || s.EnvironmentID != environment || ReleaseRoot(s.Definition.DeployPath) != root {
		return VersionProof{}
	}
	if s.Definition.ArtifactType == "FILE" && (s.GraphDeployment == nil || s.GraphDeployment.Method == "FILE") && len(s.ReleaseKey) == 36 && uuid.Validate(s.ReleaseKey) == nil {
		return VersionProof{Root: root, Owner: strings.Join([]string{project, service, environment}, ":"), FileID: s.ReleaseKey}
	}
	var c ComposeVersion
	if s.Definition.ArtifactType != "DOCKER_IMAGE" || json.Unmarshal([]byte(compose), &c) != nil || !engineName.MatchString(c.DockerEngineID) {
		return VersionProof{}
	}
	expected := "veyops-" + service[:8] + "-" + environment[:8]
	if g := s.GraphDeployment; g != nil {
		expected = ComposeProject(project, service, root)
		if g.Method != "COMPOSE" || g.ComposeProject != expected {
			return VersionProof{}
		}
	}
	if c.ComposeProject != expected || !runtimeName.MatchString(expected) {
		return VersionProof{}
	}
	if len(c.Images) == 0 {
		c.Images = []ImagePin{c.ImagePin}
	}
	if len(c.Images) > 100 || len(c.RuntimeImages) > 100 || c.RuntimeImages != nil && len(c.RuntimeImages) == 0 {
		return VersionProof{}
	}
	request := RuntimeRequest{Project: expected, EngineID: c.DockerEngineID}
	references := map[string]string{}
	for _, pin := range c.Images {
		if !runtimeReference.MatchString(pin.ImageReference) || !imageDigest.MatchString(pin.ImageID) || references[pin.ImageReference] != "" && references[pin.ImageReference] != pin.ImageID {
			return VersionProof{}
		}
		references[pin.ImageReference] = pin.ImageID
		if !slices.Contains(request.Expected, pin.ImageID) {
			request.Expected = append(request.Expected, pin.ImageID)
		}
	}
	services := map[string]bool{}
	for _, p := range c.RuntimeImages {
		if services[p.Service] || !runtimeName.MatchString(p.Service) || !imageDigest.MatchString(p.ImageID) || p.Platform != "" && !runtimePlatform.MatchString(p.Platform) {
			return VersionProof{}
		}
		services[p.Service] = true
	}
	return VersionProof{Runtime: request, Pins: c.Images, Services: c.RuntimeImages}
}

type ReplicaCheck struct {
	Name            string  `json:"name"`
	Service         string  `json:"service"`
	ImageID         string  `json:"imageId"`
	ExpectedImageID *string `json:"expectedImageId"`
	Platform        *string `json:"platform"`
	Status          string  `json:"status"`
}
type Reading struct {
	Status, Actual, Reason string
	Replicas               []ReplicaCheck
}

func (v VersionProof) CompareFile(observed string) Reading {
	if v.FileID == "" || len(observed) != 36 || uuid.Validate(observed) != nil {
		return Reading{Status: "UNKNOWN", Reason: "无法确认当前版本目录"}
	}
	r := Reading{Status: "MATCH", Actual: "releases/" + observed, Reason: "当前链接指向此目标已激活的版本目录"}
	if observed != v.FileID {
		r.Status, r.Reason = "DRIFT", "当前链接指向其他版本目录"
	}
	return r
}

// Match immutable image IDs. A different ID is meaningful only if the
// architecture is known and comparable. Do not infer equivalence from tags.
func (v VersionProof) CompareRuntime(current *RuntimeEvidence) Reading {
	if current == nil || v.Runtime.Project == "" {
		return Reading{Status: "UNKNOWN", Reason: "Docker 引擎与发布时不同或不可访问"}
	}
	byService := map[string]RuntimePin{}
	byRef := map[string]string{}
	for _, s := range v.Services {
		byService[s.Service] = s
	}
	for _, p := range v.Pins {
		byRef[p.ImageReference] = p.ImageID
	}
	r := Reading{Replicas: make([]ReplicaCheck, 0, len(current.Replicas))}
	sampled, observed := map[string]bool{}, map[string]bool{}
	var images []string
	drift, uncertain := false, false
	for _, c := range current.Replicas {
		pin := byService[c.Service]
		if v.Services == nil {
			pin.ImageID = byRef[c.Reference]
		}
		platform := current.Platforms[c.ImageID]
		if pin.Platform == "" {
			pin.Platform = current.Platforms[pin.ImageID]
		}
		check := ReplicaCheck{Name: c.Name, Service: c.Service, ImageID: c.ImageID, Status: "UNKNOWN"}
		if platform != "" {
			check.Platform = &platform
		}
		if pin.ImageID != "" {
			check.ExpectedImageID = &pin.ImageID
		}
		switch {
		case pin.ImageID == c.ImageID && c.ImageID != "" && (platform == "" || pin.Platform == "" || pin.Platform == platform):
			check.Status = "MATCH"
		case pin.ImageID != "" && pin.ImageID != c.ImageID && platform != "" && platform == pin.Platform && !strings.HasSuffix(platform, "/arm"):
			check.Status = "DRIFT"
			drift = true
		default:
			uncertain = true
		}
		if !slices.Contains(images, c.ImageID) {
			images = append(images, c.ImageID)
		}
		sampled[c.Service], observed[pin.ImageID] = true, true
		r.Replicas = append(r.Replicas, check)
	}
	r.Actual = strings.Join(images, ", ")
	if len(images) == 0 {
		r.Actual = "未发现运行实例"
	}
	var missing []string
	for _, s := range v.Services {
		if !sampled[s.Service] {
			missing = append(missing, s.Service)
		}
	}
	if v.Services == nil {
		for _, pin := range v.Pins {
			if !observed[pin.ImageID] {
				uncertain = true
			}
		}
	}
	switch {
	case len(missing) > 0:
		r.Status, r.Reason = "DRIFT", "未发现预期服务的运行实例："+strings.Join(missing, "、")
	case drift:
		r.Status, r.Reason = "DRIFT", "实例运行的镜像 ID 与此目标的发布记录不同"
	case len(r.Replicas) == 0 || uncertain:
		r.Status, r.Reason = "UNKNOWN", "缺少可关联的运行实例或同平台镜像证据"
	default:
		r.Status, r.Reason = "MATCH", "所有运行实例与此目标记录的不可变镜像 ID 一致"
	}
	return r
}
