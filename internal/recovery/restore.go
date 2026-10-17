package recovery

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type RestoreOptions struct{ Input, KeyFile, Target, TargetID, ExpectedMongoImage, DockerHost string }
type Preparation struct {
	SchemaVersion   string `json:"schemaVersion"`
	BackupID        string `json:"backupId"`
	TargetID        string `json:"targetId"`
	MongoImageID    string `json:"mongoImageId"`
	DataVolume      string `json:"dataVolume"`
	ConfigVolume    string `json:"configVolume"`
	State           string `json:"state"`
	ServicesStarted bool   `json:"servicesStarted"`
	CreationClaim   string `json:"creationClaim"`
}

func Restore(ctx context.Context, options RestoreOptions) (Result, error) {
	return restore(ctx, options, nil)
}
func restore(ctx context.Context, o RestoreOptions, provided Runner) (result Result, err error) {
	if !absent(o.Target) || !validUUID(o.TargetID) || !validImage(o.ExpectedMongoImage) || !validDockerHost(o.DockerHost) {
		return result, ErrTarget
	}
	bundle, err := loadBundle(o.Input, o.KeyFile)
	if err != nil {
		return result, err
	}
	defer cleanup(bundle.directory)
	m := bundle.manifest
	if m.MongoImageID != o.ExpectedMongoImage || m.BackupID == o.TargetID {
		return result, ErrInvalid
	}
	dataVolume, configVolume := "kubeorch-recovery-"+o.TargetID+"-data", "kubeorch-recovery-"+o.TargetID+"-config"
	if dataVolume == m.DataVolume || dataVolume == m.ConfigVolume || configVolume == m.DataVolume || configVolume == m.ConfigVolume {
		return result, ErrTarget
	}
	r := provided
	if r == nil {
		r, err = runner(bundle.directory, o.DockerHost)
		if err != nil {
			return result, err
		}
	}
	op, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	platform, err := image(op, r, m.MongoImageID, m.MongoImageDigest, m.MongoVersion)
	if err != nil || platform != m.Platform {
		return result, ErrInvalid
	}
	for _, volume := range []string{dataVolume, configVolume} {
		if err = volumeAbsent(op, r, volume); err != nil {
			return result, err
		}
	}
	claim, claimErr := newID()
	if claimErr != nil {
		return result, claimErr
	}
	// Every byte and archive member has authenticated and validated before this
	// point. A fresh target is the only externally visible write boundary.
	if os.Mkdir(o.Target, 0700) != nil || Protect(o.Target, true) != nil {
		return result, ErrTarget
	}
	state := Preparation{SchemaVersion: "kubeorch.recovery-preparation.v1", BackupID: m.BackupID, TargetID: o.TargetID, MongoImageID: m.MongoImageID, DataVolume: dataVolume, ConfigVolume: configVolume, State: "preparing", ServicesStarted: false, CreationClaim: claim}
	statePath := filepath.Join(o.Target, "recovery-state.json")
	save := func() error {
		raw, _ := json.MarshalIndent(state, "", "  ")
		return atomicState(statePath, append(raw, '\n'))
	}
	if save() != nil {
		return result, ErrInvalid
	}
	defer func() {
		if err != nil {
			state.State = "failed"
			_ = save()
		}
	}()
	configDir := filepath.Join(o.Target, "config")
	if os.Mkdir(configDir, 0700) != nil || Protect(configDir, true) != nil {
		return result, ErrInvalid
	}
	for _, member := range m.Members {
		if !strings.HasPrefix(member.Name, "config/") {
			continue
		}
		raw, readErr := readPrivate(bundle.files[member.Name], MaxConfigBytes)
		if readErr != nil || writeNew(filepath.Join(configDir, strings.TrimPrefix(member.Name, "config/")), raw) != nil {
			return result, ErrInvalid
		}
	}
	for _, volume := range []string{dataVolume, configVolume} {
		if err = createVolume(op, r, volume, o.TargetID, claim); err != nil {
			return result, err
		}
	}
	for _, volume := range []string{dataVolume, configVolume} {
		if err = verifyVolumeClaim(op, r, volume, o.TargetID, claim); err != nil {
			return result, err
		}
	}
	if err = restoreVolume(op, r, m, bundle.files["mongo/data.tar.gz"], dataVolume, o.TargetID); err != nil {
		return result, err
	}
	if err = restoreVolume(op, r, m, bundle.files["mongo/config.tar.gz"], configVolume, o.TargetID); err != nil {
		return result, err
	}
	if op.Err() != nil {
		return result, ErrDocker
	}
	state.State = "prepared"
	if err = save(); err != nil {
		return result, err
	}
	result = manifestResult(m)
	result.BundleSHA256 = bundle.hash
	result.TargetID = o.TargetID
	result.TargetDirectory = o.Target
	result.DataVolume = dataVolume
	result.ConfigVolume = configVolume
	result.State = "prepared"
	return result, nil
}
