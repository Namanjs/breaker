package flagsmith

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

const defaultManagementURL = "https://api.flagsmith.com/api/v1"

type ManagementClient struct {
	url  string
	key  string
	edge *EdgeClient
}

func NewManagementClient(apiURL, orgAPIKey string, edge *EdgeClient) *ManagementClient {
	if apiURL == "" {
		apiURL = defaultManagementURL
	}
	return &ManagementClient{url: strings.TrimRight(apiURL, "/"), key: orgAPIKey, edge: edge}
}

func (m *ManagementClient) request(ctx context.Context, method, endpoint string, body, out any) error {
	raw, err := requestJSON(ctx, method, endpoint, "Authorization", "Api-Key "+m.key, body)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func listManagement[T any](ctx context.Context, m *ManagementClient, path string) ([]T, error) {
	endpoint, err := url.Parse(m.url + path)
	if err != nil || endpoint.Host == "" || endpoint.User != nil {
		return nil, errors.New("invalid Flagsmith Management API URL")
	}
	origin := endpoint
	visited := make(map[string]bool)
	var items []T
	for {
		if visited[endpoint.String()] {
			return nil, errors.New("Flagsmith pagination loop")
		}
		visited[endpoint.String()] = true
		var raw json.RawMessage
		if err := m.request(ctx, http.MethodGet, endpoint.String(), nil, &raw); err != nil {
			return nil, err
		}
		if bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) {
			var page []T
			if err := json.Unmarshal(raw, &page); err != nil {
				return nil, err
			}
			return append(items, page...), nil
		}
		var page struct {
			Next    string `json:"next"`
			Results []T    `json:"results"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, err
		}
		if page.Results == nil {
			return nil, errors.New("Flagsmith list is missing results")
		}
		items = append(items, page.Results...)
		if page.Next == "" {
			return items, nil
		}
		endpoint, err = endpoint.Parse(page.Next)
		if err != nil || endpoint.Host != origin.Host || endpoint.Scheme != origin.Scheme || endpoint.User != nil {
			return nil, errors.New("invalid Flagsmith pagination URL")
		}
	}
}

func projectPath(projectID int, resource string) string {
	return fmt.Sprintf("/projects/%d/%s/", projectID, resource)
}

type managementState struct {
	ID             int                    `json:"id"`
	Feature        int                    `json:"feature"`
	Environment    int                    `json:"environment"`
	FeatureSegment int                    `json:"feature_segment"`
	Identity       int                    `json:"identity"`
	Version        string                 `json:"environment_feature_version"`
	Enabled        bool                   `json:"enabled"`
	Value          json.RawMessage        `json:"feature_state_value"`
	Allocations    []managementAllocation `json:"multivariate_feature_state_values,omitempty"`
}

type managementAllocation struct {
	ID         int     `json:"id,omitempty"`
	OptionID   int     `json:"multivariate_feature_option"`
	Percentage float64 `json:"percentage_allocation"`
}

type managementOption struct {
	ID                int     `json:"id,omitempty"`
	Type              string  `json:"type"`
	Value             string  `json:"string_value"`
	DefaultPercentage float64 `json:"default_percentage_allocation"`
}

func (s managementState) isCurrent(enabled bool, value *string) bool {
	if s.Enabled != enabled {
		return false
	}
	var current *string
	if bytes.HasPrefix(bytes.TrimSpace(s.Value), []byte("{")) {
		var fields struct {
			Type        string  `json:"type"`
			StringValue *string `json:"string_value"`
		}
		if json.Unmarshal(s.Value, &fields) != nil || (fields.Type != "" && fields.Type != "unicode") {
			return false
		}
		current = fields.StringValue
	} else if len(s.Value) > 0 && json.Unmarshal(s.Value, &current) != nil {
		return false
	}
	return (value == nil && current == nil) || (value != nil && current != nil && *current == *value)
}

func (m *ManagementClient) EnsureFeature(ctx context.Context, projectID int, envKey, name string, enabled bool, value *string) (int, error) {
	return m.ensureFeature(ctx, projectID, envKey, name, enabled, value, nil)
}

// For a toggle, options is nil and Flagsmith carries the current allocations forward.
func (m *ManagementClient) ensureFeature(ctx context.Context, projectID int, envKey, name string, enabled bool, value *string, options []managementOption) (int, error) {
	path := projectPath(projectID, "features")
	features, err := listManagement[Feature](ctx, m, path)
	if err != nil {
		return 0, fmt.Errorf("list project features: %w", err)
	}
	var feature struct {
		Feature
		Options []managementOption `json:"multivariate_options"`
	}
	for _, candidate := range features {
		if candidate.Name == name {
			feature.Feature = candidate
			break
		}
	}
	if feature.ID == 0 {
		// Project-wide creation starts disabled. Configure only the target environment below.
		body := map[string]any{"name": name, "type": "STANDARD", "default_enabled": false}
		if len(options) > 0 {
			body["type"] = "MULTIVARIATE"
			body["initial_value"] = value
			body["multivariate_options"] = options
		}
		if err := m.request(ctx, http.MethodPost, m.url+path, body, &feature); err != nil {
			return 0, fmt.Errorf("create feature %q: %w", name, err)
		}
		if feature.ID <= 0 {
			return 0, fmt.Errorf("create feature %q: missing feature ID", name)
		}
	}
	if len(options) > 0 && len(feature.Options) == 0 {
		if err := m.request(ctx, http.MethodGet, fmt.Sprintf("%s%s%d/", m.url, path, feature.ID), nil, &feature); err != nil {
			return 0, fmt.Errorf("get options for %q: %w", name, err)
		}
	}
	if name == ExperimentTransferFlag && feature.Type != "MULTIVARIATE" {
		return 0, fmt.Errorf("feature %q must be MULTIVARIATE", name)
	}
	statesPath := "/environments/" + url.PathEscape(envKey) + "/featurestates/"
	states, err := listManagement[managementState](ctx, m, fmt.Sprintf("%s?feature=%d", statesPath, feature.ID))
	if err != nil {
		return 0, fmt.Errorf("list environment states for %q: %w", name, err)
	}
	for _, state := range states {
		if state.Feature != feature.ID || state.FeatureSegment != 0 || state.Identity != 0 {
			continue
		}
		var allocations []managementAllocation
		for _, option := range options {
			var id int
			for _, current := range feature.Options {
				if current.Value == option.Value {
					id = current.ID
					break
				}
			}
			if id == 0 {
				return 0, fmt.Errorf("feature %q is missing a baseline multivariate option", name)
			}
			allocation := managementAllocation{OptionID: id, Percentage: option.DefaultPercentage}
			for _, current := range state.Allocations {
				if current.OptionID == id {
					allocation.ID = current.ID
					break
				}
			}
			allocations = append(allocations, allocation)
		}
		rewriteAllocations := len(allocations) > 0 && !sameAllocations(allocations, state.Allocations)
		if rewriteAllocations || !state.isCurrent(enabled, value) {
			var err error
			entry := versionState{Enabled: enabled, Value: unicodeValue(value)}
			if rewriteAllocations {
				entry.Allocations = allocations
			}
			if state.Version != "" {
				err = m.publishVersion(ctx, state.Environment, feature.ID, versionChanges{Update: []versionState{entry}})
			} else if name == ExperimentTransferFlag {
				err = m.request(ctx, http.MethodPatch, fmt.Sprintf("%s%s%d/", m.url, featureStatesPath, state.ID), entry, nil)
			} else {
				update := map[string]any{"enabled": enabled, "feature_state_value": value}
				err = m.request(ctx, http.MethodPut, fmt.Sprintf("%s%s%d/", m.url, statesPath, state.ID), update, nil)
			}
			if err != nil {
				return 0, fmt.Errorf("set environment default for %q: %w", name, err)
			}
		}
		return feature.ID, nil
	}
	return 0, fmt.Errorf("feature %q has no default state in the target environment", name)
}

func sameAllocations(want, current []managementAllocation) bool {
	if len(want) != len(current) {
		return false
	}
	for _, expected := range want {
		if !slices.ContainsFunc(current, func(actual managementAllocation) bool {
			return actual.OptionID == expected.OptionID && actual.Percentage == expected.Percentage
		}) {
			return false
		}
	}
	return true
}

func (m *ManagementClient) EnsureSegment(ctx context.Context, projectID int, name, conditionOp, property, value string) (int, error) {
	if conditionOp != "EQUAL" && conditionOp != "PERCENTAGE_SPLIT" {
		return 0, fmt.Errorf("unsupported segment operator %q", conditionOp)
	}
	path := projectPath(projectID, "segments")
	segments, err := listManagement[SegmentSummary](ctx, m, path)
	if err != nil {
		return 0, fmt.Errorf("list project segments: %w", err)
	}
	for _, segment := range segments {
		if segment.Name == name {
			return segment.ID, nil
		}
	}
	condition := map[string]any{"operator": conditionOp, "property": nil, "value": value}
	if property != "" {
		condition["property"] = property
	}
	body := map[string]any{
		"name": name,
		"rules": []any{map[string]any{
			"type":  "ALL",
			"rules": []any{map[string]any{"type": "ANY", "conditions": []any{condition}}},
		}},
	}
	var segment SegmentSummary
	if err := m.request(ctx, http.MethodPost, m.url+path, body, &segment); err != nil {
		return 0, fmt.Errorf("create segment %q: %w", name, err)
	}
	if segment.ID <= 0 {
		return 0, fmt.Errorf("create segment %q: missing segment ID", name)
	}
	return segment.ID, nil
}

const featureSegmentsPath = "/features/feature-segments/"
const featureStatesPath = "/features/featurestates/"

type featureStateValue struct {
	Type   string  `json:"type"`
	String *string `json:"string_value"`
}

func unicodeValue(value *string) featureStateValue {
	return featureStateValue{Type: "unicode", String: value}
}

type versionSegment struct {
	ID       int `json:"segment"`
	Priority int `json:"priority"`
}

type versionState struct {
	Enabled     bool                   `json:"enabled"`
	Value       featureStateValue      `json:"feature_state_value"`
	Segment     *versionSegment        `json:"feature_segment,omitempty"`
	Allocations []managementAllocation `json:"multivariate_feature_state_values,omitempty"`
}

type versionChanges struct {
	Create []versionState `json:"feature_states_to_create,omitempty"`
	Update []versionState `json:"feature_states_to_update,omitempty"`
	Delete []int          `json:"segment_ids_to_delete_overrides,omitempty"`
}

func (m *ManagementClient) publishVersion(ctx context.Context, envID, featureID int, changes versionChanges) error {
	body := struct {
		versionChanges
		PublishImmediately bool `json:"publish_immediately"`
	}{changes, true}
	endpoint := fmt.Sprintf("%s/environments/%d/features/%d/versions/", m.url, envID, featureID)
	return m.request(ctx, http.MethodPost, endpoint, body, nil)
}

func (m *ManagementClient) listFeatureStates(ctx context.Context, envID, featureID int) ([]managementState, error) {
	states, err := listManagement[managementState](ctx, m, fmt.Sprintf("%s?environment=%d&feature=%d", featureStatesPath, envID, featureID))
	if err != nil {
		return nil, fmt.Errorf("list feature %d states: %w", featureID, err)
	}
	return states, nil
}

func defaultFeatureState(states []managementState, featureID int) (managementState, error) {
	for _, state := range states {
		if state.Feature == featureID && state.FeatureSegment == 0 && state.Identity == 0 {
			return state, nil
		}
	}
	return managementState{}, fmt.Errorf("feature %d has no default state in the target environment", featureID)
}

type featureSegment struct {
	ID       int `json:"id"`
	Segment  int `json:"segment"`
	Priority int `json:"priority"`
}

func (m *ManagementClient) listFeatureSegments(ctx context.Context, envID, featureID int) ([]featureSegment, error) {
	items, err := listManagement[featureSegment](ctx, m, fmt.Sprintf("%s?environment=%d&feature=%d", featureSegmentsPath, envID, featureID))
	if err != nil {
		return nil, fmt.Errorf("list feature %d segment overrides: %w", featureID, err)
	}
	return items, nil
}

func (m *ManagementClient) UpsertSegmentOverride(ctx context.Context, projectID, envID int, _ string, featureID, segmentID, priority int, enabled bool, value *string) error {
	if priority < 0 {
		return errors.New("segment priority must be non-negative")
	}
	features, err := listManagement[Feature](ctx, m, projectPath(projectID, "features"))
	if err != nil {
		return fmt.Errorf("list project features: %w", err)
	}
	for _, feature := range features {
		if feature.ID == featureID {
			if err := ValidateOp(PolicyOp{Type: UpsertSegmentOverride, FeatureName: feature.Name, SegmentName: fmt.Sprint(segmentID), Priority: priority}); err != nil {
				return err
			}
			return m.upsertSegmentOverride(ctx, envID, featureID, segmentID, priority, enabled, value)
		}
	}
	return fmt.Errorf("feature %d is missing from project %d", featureID, projectID)
}

func (m *ManagementClient) upsertSegmentOverride(ctx context.Context, envID, featureID, segmentID, priority int, enabled bool, value *string) error {
	segments, err := m.listFeatureSegments(ctx, envID, featureID)
	if err != nil {
		return err
	}
	var link featureSegment
	for _, item := range segments {
		if item.Segment == segmentID {
			link = item
			break
		}
	}
	states, err := m.listFeatureStates(ctx, envID, featureID)
	if err != nil {
		return err
	}
	defaultState, err := defaultFeatureState(states, featureID)
	if err != nil {
		return err
	}
	var override managementState
	for _, state := range states {
		if link.ID != 0 && state.FeatureSegment == link.ID && state.Feature == featureID {
			override = state
			break
		}
	}
	if defaultState.Version != "" {
		if override.ID != 0 && override.isCurrent(enabled, value) && link.Priority == priority {
			return nil
		}
		entry := versionState{Enabled: enabled, Value: unicodeValue(value), Segment: &versionSegment{ID: segmentID, Priority: priority}}
		if link.ID == 0 {
			return m.publishVersion(ctx, envID, featureID, versionChanges{Create: []versionState{entry}})
		}
		return m.publishVersion(ctx, envID, featureID, versionChanges{Update: []versionState{entry}})
	}
	if link.ID == 0 {
		body := map[string]int{"feature": featureID, "segment": segmentID, "environment": envID}
		if err := m.request(ctx, http.MethodPost, m.url+featureSegmentsPath, body, &link); err != nil {
			return fmt.Errorf("create feature-segment link: %w", err)
		}
		if link.ID <= 0 {
			return errors.New("create feature-segment link: missing link ID")
		}
	}
	method, endpoint := http.MethodPost, m.url+featureStatesPath
	if override.ID != 0 {
		method, endpoint = http.MethodPatch, fmt.Sprintf("%s%s%d/", m.url, featureStatesPath, override.ID)
	}
	if override.ID == 0 || !override.isCurrent(enabled, value) {
		body := map[string]any{
			"environment": envID, "feature": featureID, "feature_segment": link.ID, "enabled": enabled,
		}
		if value != nil || method == http.MethodPatch {
			body["feature_state_value"] = unicodeValue(value)
		}
		if err := m.request(ctx, method, endpoint, body, nil); err != nil {
			return fmt.Errorf("write segment feature state: %w", err)
		}
	}
	if link.Priority != priority {
		priorities := []map[string]int{{"id": link.ID, "priority": priority}}
		if err := m.request(ctx, http.MethodPost, m.url+featureSegmentsPath+"update-priorities/", priorities, nil); err != nil {
			return fmt.Errorf("update segment priority: %w", err)
		}
	}
	return nil
}

func (m *ManagementClient) RemoveSegmentOverride(ctx context.Context, envID, featureID, segmentID int) error {
	if segmentID <= 0 {
		return nil
	}
	return m.removeSegmentOverrides(ctx, envID, featureID, segmentID)
}

// A zero segment ID removes every override for the feature.
func (m *ManagementClient) removeSegmentOverrides(ctx context.Context, envID, featureID, segmentID int) error {
	items, err := m.listFeatureSegments(ctx, envID, featureID)
	if err != nil {
		return err
	}
	var ids, links []int
	for _, item := range items {
		if segmentID == 0 || item.Segment == segmentID {
			ids = append(ids, item.Segment)
			links = append(links, item.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	states, err := m.listFeatureStates(ctx, envID, featureID)
	if err != nil {
		return err
	}
	state, err := defaultFeatureState(states, featureID)
	if err != nil {
		return err
	}
	if state.Version != "" {
		return m.publishVersion(ctx, envID, featureID, versionChanges{Delete: ids})
	}
	for _, id := range links {
		if err := m.deleteFeatureSegment(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

func (m *ManagementClient) deleteFeatureSegment(ctx context.Context, id int) error {
	err := m.request(ctx, http.MethodDelete, fmt.Sprintf("%s%s%d/", m.url, featureSegmentsPath, id), nil, nil)
	var status *responseError
	if errors.As(err, &status) && status.Status == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return fmt.Errorf("delete feature-segment %d: %w", id, err)
	}
	return nil
}
