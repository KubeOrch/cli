package readonlymcp

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
)

const toolDeploymentRollout = "kubeorch_deployment_rollout"
const keyRollout = "rollout"
const keyResourceUID = "resourceUid"

var rolloutReasons = []string{"rollout_complete", "rollout_progressing", "progress_deadline_exceeded", "replica_failure", "paused", "terminating", "generation_lag", "coverage_unavailable", "projection_unavailable", "revision_unavailable", "replicaset_ambiguous", "replicaset_unavailable", "replica_mismatch", "scaled_to_zero"}
var rolloutConditionReasons = []string{"NewReplicaSetCreated", "FoundNewReplicaSet", "ReplicaSetUpdated", "NewReplicaSetAvailable", "ProgressDeadlineExceeded", "ReplicaSetCreateError", "DeploymentPaused", "DeploymentResumed", "MinimumReplicasAvailable", "MinimumReplicasUnavailable", "FailedCreate", "FailedDelete", "Unknown"}

func isRollout(def toolDefinition) bool { return def.projection == keyRollout }
func validRolloutName(name string) bool {
	if !resourceNamePattern.MatchString(name) {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if !namespacePattern.MatchString(label) {
			return false
		}
	}
	return true
}
func rolloutHash(resource, namespace, name string) string {
	h := sha256.Sum256([]byte("apps/v1\x00" + resource + "\x00" + namespace + "\x00" + name))
	return hex.EncodeToString(h[:])
}
func rolloutFresh(raw any, now time.Time) bool {
	at, valid := boundedTime(raw, now)
	return valid && !at.Before(now.Add(-2*time.Minute)) && !at.After(now.Add(5*time.Second))
}
func rolloutSource(raw any, args Arguments) (map[string]any, bool) {
	source, ok := raw.(map[string]any)
	if !ok || !closedObject(source, []string{keyWorkspaceID, keyRegistrationID, keySessionID, keyEnvironmentID, keyNamespace, keyResourceID, keyResource}, nil) {
		return nil, false
	}
	for key, expected := range map[string]string{keyWorkspaceID: args.WorkspaceID, keyRegistrationID: args.RegistrationID, keyEnvironmentID: args.EnvironmentID} {
		if !canonicalID(source[key]) || source[key] != expected {
			return nil, false
		}
	}
	resource, ok := source[keyResource].(map[string]any)
	if !ok || !closedObject(resource, []string{"group", "version", keyResource, keyName, "uid"}, nil) || resource["group"] != "apps" || resource["version"] != "v1" || resource[keyResource] != "deployments" || resource["uid"] != args.ResourceUID || !canonicalID(source[keySessionID]) || source[keyNamespace] != args.Namespace || source[keyResourceID] != args.ResourceID {
		return nil, false
	}
	name, ok := resource[keyName].(string)
	return source, ok && validRolloutName(name) && rolloutHash("deployments", args.Namespace, name) == args.ResourceID
}
func validRolloutCoverage(raw any) bool {
	coverage, ok := raw.(map[string]any)
	if !ok || !closedObject(coverage, []string{keySchemaVersion, "complete", "resources"}, nil) || coverage[keySchemaVersion] != "kubeorch.rollout-coverage.v1" || coverage["complete"] != true {
		return false
	}
	resources, ok := coverage["resources"].([]any)
	if !ok || len(resources) != 2 {
		return false
	}
	seen := map[string]bool{}
	for _, raw := range resources {
		resource, ok := raw.(map[string]any)
		if !ok || !closedObject(resource, []string{"group", "version", keyResource}, nil) || resource["group"] != "apps" || resource["version"] != "v1" || !oneOf(resource[keyResource], "deployments", "replicasets") {
			return false
		}
		name := resource[keyResource].(string)
		if seen[name] {
			return false
		}
		seen[name] = true
	}
	return true
}
func validRolloutProjection(facts map[string]any, kind string) bool {
	required := []string{keySchemaVersion, keyKind, "generation", keyObservedGeneration, "desiredReplicas", "replicas", "readyReplicas", "availableReplicas", "deleting", "conditions"}
	optional := []string{"revision", "controllerOwner"}
	if kind == "Deployment" {
		required = append(required, "updatedReplicas", "unavailableReplicas", "paused")
		optional = []string{"revision"}
	}
	if !closedObject(facts, required, optional) || facts[keySchemaVersion] != "kubeorch.rollout-object.v1" || facts[keyKind] != kind {
		return false
	}
	for _, key := range []string{"generation", keyObservedGeneration, "revision", "desiredReplicas", "replicas", "readyReplicas", "availableReplicas", "updatedReplicas", "unavailableReplicas"} {
		value, present := facts[key]
		if !present {
			continue
		}
		min, max := float64(0), float64(1e6)
		if key == "generation" || key == "revision" {
			min = 1
		}
		if key == "generation" || key == keyObservedGeneration || key == "revision" {
			max = 9e15
		}
		if _, ok := boundedInteger(value, min, max); !ok {
			return false
		}
	}
	if _, ok := facts["deleting"].(bool); !ok {
		return false
	}
	if kind == "Deployment" {
		if _, ok := facts["paused"].(bool); !ok {
			return false
		}
	}
	conditions, ok := facts["conditions"].([]any)
	if !ok || len(conditions) > 3 {
		return false
	}
	seen := map[string]bool{}
	for _, raw := range conditions {
		condition, ok := raw.(map[string]any)
		if !ok || !closedObject(condition, []string{"type", keyStatus, "reasonCode"}, nil) || !oneOf(condition[keyStatus], "True", "False", "Unknown") || !oneOf(condition["reasonCode"], rolloutConditionReasons...) {
			return false
		}
		typ, ok := condition["type"].(string)
		if !ok || seen[typ] || kind == "ReplicaSet" && typ != "ReplicaFailure" || kind == "Deployment" && !oneOf(typ, "Progressing", "Available", "ReplicaFailure") {
			return false
		}
		seen[typ] = true
	}
	if owner, present := facts["controllerOwner"]; present {
		value, ok := owner.(map[string]any)
		if !ok || !closedObject(value, []string{keyKind, keyName, "uid"}, nil) || value[keyKind] != "Deployment" {
			return false
		}
		name, nameOK := value[keyName].(string)
		uid, uidOK := value["uid"].(string)
		if !nameOK || !validRolloutName(name) || !uidOK || !boundedIdentity(uid, 128) {
			return false
		}
	}
	return true
}
func rolloutCondition(facts map[string]any, typ, status, reason string) bool {
	for _, raw := range facts["conditions"].([]any) {
		row := raw.(map[string]any)
		if row["type"] == typ && row[keyStatus] == status && (reason == "" || row["reasonCode"] == reason) {
			return true
		}
	}
	return false
}
func rolloutComplete(deployment map[string]any, replicaSets []any, current string) bool {
	facts, ok := deployment["facts"].(map[string]any)
	if !ok || facts["revision"] == nil || facts["paused"] != false || facts["deleting"] != false || facts[keyObservedGeneration] != facts["generation"] || !rolloutCondition(facts, "Progressing", "True", "NewReplicaSetAvailable") || !rolloutCondition(facts, "Available", "True", "") || rolloutCondition(facts, "ReplicaFailure", "True", "") || facts["unavailableReplicas"] != float64(0) {
		return false
	}
	desired := facts["desiredReplicas"]
	for _, key := range []string{"replicas", "readyReplicas", "availableReplicas", "updatedReplicas"} {
		if facts[key] != desired {
			return false
		}
	}
	found := false
	for _, raw := range replicaSets {
		row := raw.(map[string]any)
		rs, ok := row["facts"].(map[string]any)
		if !ok {
			return false
		}
		if row["uid"] != current {
			if rs["revision"] == nil || rs["revision"] == facts["revision"] || rs[keyObservedGeneration] != rs["generation"] || rs["replicas"] != float64(0) || rs["desiredReplicas"] != float64(0) || rs["readyReplicas"] != float64(0) || rs["availableReplicas"] != float64(0) {
				return false
			}
			continue
		}
		if found || rs["revision"] != facts["revision"] || rs["deleting"] != false || rs[keyObservedGeneration] != rs["generation"] || rolloutCondition(rs, "ReplicaFailure", "True", "") {
			return false
		}
		found = true
		for _, key := range []string{"desiredReplicas", "replicas", "readyReplicas", "availableReplicas"} {
			if rs[key] != desired {
				return false
			}
		}
	}
	return found
}

// Bind every status/reason to admitted controller facts. An enum alone cannot
// authorize a completion, failure or paused claim in an untrusted response.
func supportedRolloutAssessment(data, deployment map[string]any, sets []any) (string, []string, string) {
	unknown := func(reason string) (string, []string, string) { return "unknown", []string{reason}, "" }
	if data["coverage"] == nil {
		return unknown("coverage_unavailable")
	}
	d, ok := deployment["facts"].(map[string]any)
	if !ok {
		return unknown("projection_unavailable")
	}
	if d["deleting"] == true {
		return "terminating", []string{"terminating"}, ""
	}
	if d["paused"] == true {
		return "paused", []string{"paused"}, ""
	}
	if d[keyObservedGeneration] != d["generation"] {
		return unknown("generation_lag")
	}
	if d["revision"] == nil {
		return unknown("revision_unavailable")
	}
	var matching []map[string]any
	for _, raw := range sets {
		row := raw.(map[string]any)
		facts := row["facts"].(map[string]any)
		if facts["revision"] == nil {
			return unknown("revision_unavailable")
		}
		if facts["revision"] == d["revision"] {
			matching = append(matching, row)
		}
	}
	if len(matching) == 0 {
		return unknown("replicaset_unavailable")
	}
	if len(matching) != 1 {
		return unknown("replicaset_ambiguous")
	}
	current := matching[0]
	facts := current["facts"].(map[string]any)
	uid := current["uid"].(string)
	if facts["deleting"] == true {
		return unknown("replicaset_unavailable")
	}
	if facts[keyObservedGeneration] != facts["generation"] {
		return unknown("generation_lag")
	}
	if rolloutCondition(d, "Progressing", "False", "ProgressDeadlineExceeded") {
		return "failed", []string{"progress_deadline_exceeded"}, uid
	}
	if rolloutCondition(d, "ReplicaFailure", "True", "") || rolloutCondition(facts, "ReplicaFailure", "True", "") || rolloutCondition(d, "Progressing", "False", "ReplicaSetCreateError") {
		return "failed", []string{"replica_failure"}, uid
	}
	for _, raw := range sets {
		row := raw.(map[string]any)
		rs := row["facts"].(map[string]any)
		if row["uid"] != uid && rs[keyObservedGeneration] != rs["generation"] {
			return unknown("generation_lag")
		}
	}
	if rolloutComplete(deployment, sets, uid) {
		reasons := []string{"rollout_complete"}
		if d["desiredReplicas"] == float64(0) {
			reasons = append(reasons, "scaled_to_zero")
		}
		return "complete", reasons, uid
	}
	if rolloutCondition(d, "Progressing", "True", "") {
		return "progressing", []string{"rollout_progressing", "replica_mismatch"}, uid
	}
	return "unknown", []string{"projection_unavailable"}, uid
}
func projectRollout(data map[string]any, args Arguments, now time.Time) (map[string]any, error) {
	if !closedObject(data, []string{keySchemaVersion, keySource, keyReceivedAt, "snapshotRevision", "availability", "assessment", "deployment", "replicaSets", "boundaries"}, []string{"coverage", "currentReplicaSetUid"}) || data[keySchemaVersion] != "kubeorch.rollout.v1" || !rolloutFresh(data[keyReceivedAt], now) || !oneOf(data["availability"], "available", "unavailable") {
		return nil, errResponse
	}
	if _, ok := boundedInteger(data["snapshotRevision"], 1, 9e15); !ok {
		return nil, errResponse
	}
	source, ok := rolloutSource(data[keySource], args)
	if !ok {
		return nil, errResponse
	}
	if coverage, present := data["coverage"]; present && !validRolloutCoverage(coverage) {
		return nil, errResponse
	}
	boundaries, ok := data["boundaries"].([]any)
	if !ok || len(boundaries) != 3 || boundaries[0] != "read_only" || boundaries[1] != "controller_report_only" || boundaries[2] != "no_application_or_release_equivalence" {
		return nil, errResponse
	}
	assessment, ok := data["assessment"].(map[string]any)
	if !ok || !closedObject(assessment, []string{"state", "reasons", "scaledToZero"}, nil) || !oneOf(assessment["state"], "complete", "progressing", "failed", "paused", "terminating", "unknown") {
		return nil, errResponse
	}
	scaled, ok := assessment["scaledToZero"].(bool)
	if !ok {
		return nil, errResponse
	}
	reasons, ok := assessment["reasons"].([]any)
	if !ok || len(reasons) < 1 || len(reasons) > 8 {
		return nil, errResponse
	}
	seenReasons := map[string]bool{}
	for _, reason := range reasons {
		if !oneOf(reason, rolloutReasons...) || seenReasons[reason.(string)] {
			return nil, errResponse
		}
		seenReasons[reason.(string)] = true
	}
	deployment, ok := data["deployment"].(map[string]any)
	if !ok || !validRolloutResource(deployment, "Deployment", args.Namespace, now) || deployment[keyResourceID] != args.ResourceID || deployment["uid"] != args.ResourceUID || deployment[keyName] != source[keyResource].(map[string]any)[keyName] {
		return nil, errResponse
	}
	sets, ok := data["replicaSets"].([]any)
	if !ok || len(sets) > 32 {
		return nil, errResponse
	}
	seen := map[string]bool{}
	projected := make([]any, 0, len(sets))
	for _, raw := range sets {
		row, ok := raw.(map[string]any)
		if !ok || !validRolloutResource(row, "ReplicaSet", args.Namespace, now) {
			return nil, errResponse
		}
		uid := row["uid"].(string)
		key := row[keyResourceID].(string)
		if seen[uid] || seen[key] {
			return nil, errResponse
		}
		seen[uid], seen[key] = true, true
		facts, ok := row["facts"].(map[string]any)
		if !ok {
			return nil, errResponse
		}
		owner, ok := facts["controllerOwner"].(map[string]any)
		if !ok || owner["uid"] != args.ResourceUID || owner[keyName] != deployment[keyName] {
			return nil, errResponse
		}
		projected = append(projected, projectRolloutResource(row))
	}
	current := ""
	if raw, present := data["currentReplicaSetUid"]; present {
		current, ok = raw.(string)
		if !ok || !boundedIdentity(current, 128) {
			return nil, errResponse
		}
		found := false
		for _, raw := range sets {
			if raw.(map[string]any)["uid"] == current {
				found = true
			}
		}
		if !found {
			return nil, errResponse
		}
	}
	if data["availability"] == "unavailable" && assessment["state"] != "unknown" {
		return nil, errResponse
	}
	if assessment["state"] == "complete" {
		if data["availability"] != "available" || !validRolloutCoverage(data["coverage"]) || !rolloutComplete(deployment, sets, current) {
			return nil, errResponse
		}
		facts := deployment["facts"].(map[string]any)
		if scaled != (facts["desiredReplicas"] == float64(0)) {
			return nil, errResponse
		}
	} else if scaled {
		return nil, errResponse
	}
	expectedState, expectedReasons, expectedUID := supportedRolloutAssessment(data, deployment, sets)
	availability := "available"
	if expectedState == "unknown" {
		availability = "unavailable"
	}
	if assessment["state"] != expectedState || data["availability"] != availability || current != expectedUID || len(reasons) != len(expectedReasons) {
		return nil, errResponse
	}
	for index, reason := range expectedReasons {
		if reasons[index] != reason {
			return nil, errResponse
		}
	}
	out := pick(data, keySchemaVersion, keyReceivedAt, "snapshotRevision", "availability", "currentReplicaSetUid")
	out[keySource] = projectAgentSource(source)
	out["assessment"] = assessment
	out["deployment"] = projectRolloutResource(deployment)
	out["replicaSets"] = projected
	out["boundaries"] = boundaries
	if coverage, present := data["coverage"]; present {
		out["coverage"] = coverage
	}
	return out, nil
}
func validRolloutResource(row map[string]any, kind, namespace string, now time.Time) bool {
	if !closedObject(row, []string{keyResourceID, keyName, "uid", keyObservedAt}, []string{"facts"}) || !rolloutFresh(row[keyObservedAt], now) {
		return false
	}
	name, ok := row[keyName].(string)
	uid, uidOK := row["uid"].(string)
	resource := "replicasets"
	if kind == "Deployment" {
		resource = "deployments"
	}
	if !ok || !validRolloutName(name) || !uidOK || !boundedIdentity(uid, 128) || row[keyResourceID] != rolloutHash(resource, namespace, name) {
		return false
	}
	if raw, present := row["facts"]; present {
		facts, ok := raw.(map[string]any)
		if !ok || !validRolloutProjection(facts, kind) {
			return false
		}
	}
	return true
}
func projectRolloutResource(row map[string]any) map[string]any {
	out := pick(row, keyResourceID, "uid", keyObservedAt)
	out[keyName] = text(row[keyName])
	if raw, present := row["facts"]; present {
		facts := raw.(map[string]any)
		clone := map[string]any{}
		for key, value := range facts {
			clone[key] = value
		}
		if raw, ok := clone["controllerOwner"]; ok {
			owner := raw.(map[string]any)
			clone["controllerOwner"] = map[string]any{keyKind: owner[keyKind], keyName: text(owner[keyName]), "uid": owner["uid"]}
		}
		out["facts"] = clone
	}
	return out
}
