package deliveryexec

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// Definition is kept as raw JSON because published definitions bind ordered
// arrays and the serialized authored fields to a specific profile version.
type ProfileInput struct {
	ProjectID, ServiceID, FlowID string
	GraphVersion                 int
	Definition                   json.RawMessage
	Fields                       []string
}
type ProfileIdentity struct {
	ID             string   `json:"id"`
	VersionID      string   `json:"versionId"`
	AuthoredFields []string `json:"authoredFields"`
}

// ProfileJSON preserves literal HTML characters in authored shell and Compose fields.
func ProfileJSON(value any) (json.RawMessage, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'}), nil
}

func profileKey(parts ...any) (string, error) {
	data, err := ProfileJSON(parts)
	if err != nil {
		return "", err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	return digest[:8] + "-" + digest[8:12] + "-8" + digest[13:16] + "-a" + digest[17:20] + "-" + digest[20:32], nil
}

func GraphScopeID(kind, project string) string {
	// Strings are always JSON encodable.
	id, _ := profileKey("execution-graph", kind, project)
	return id
}

func PlanProfile(input ProfileInput) (ProfileIdentity, error) {
	def := bytes.TrimSpace(input.Definition)
	if input.ProjectID == "" || input.ServiceID == "" || input.FlowID == "" || input.GraphVersion < 0 || len(def) == 0 || def[0] != '{' || !json.Valid(def) {
		return ProfileIdentity{}, errors.New("执行图发布配置无效")
	}
	fields := append([]string{}, input.Fields...)
	slices.Sort(fields)
	fields = slices.Compact(fields)
	id, err := profileKey("execution-graph", input.ProjectID, input.ServiceID, input.FlowID, input.GraphVersion, json.RawMessage(def), fields)
	if err != nil {
		return ProfileIdentity{}, err
	}
	version, err := profileKey(id, "definition")
	return ProfileIdentity{ID: id, VersionID: version, AuthoredFields: fields}, err
}
