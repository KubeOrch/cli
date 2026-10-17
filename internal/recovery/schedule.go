package recovery

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type Schedule struct {
	SchemaVersion   string `json:"schemaVersion"`
	ScheduleID      string `json:"scheduleId"`
	Enabled         bool   `json:"enabled"`
	SourceFile      string `json:"sourceFile"`
	KeyFile         string `json:"keyFile"`
	OutputDirectory string `json:"outputDirectory"`
	IntervalMinutes int    `json:"intervalMinutes"`
	RetainCopies    int    `json:"retainCopies"`
}
type BackupReceipt struct {
	Slot     int64  `json:"slot"`
	BackupID string `json:"backupId"`
	Filename string `json:"filename"`
	SHA256   string `json:"sha256"`
}
type scheduleState struct {
	SchemaVersion     string          `json:"schemaVersion"`
	ScheduleID        string          `json:"scheduleId"`
	PlanSHA256        string          `json:"planSha256"`
	LastCompletedSlot int64           `json:"lastCompletedSlot"`
	RunningSlot       int64           `json:"runningSlot"`
	State             string          `json:"state"`
	Receipts          []BackupReceipt `json:"receipts"`
}
type ScheduleResult struct {
	SchemaVersion string    `json:"schemaVersion"`
	ScheduleID    string    `json:"scheduleId"`
	Enabled       bool      `json:"enabled"`
	State         string    `json:"state"`
	NextDue       time.Time `json:"nextDue"`
	Backup        *Result   `json:"backup,omitempty"`
}

func readSchedule(file string) (Schedule, []byte, error) {
	var s Schedule
	raw, err := readPrivate(file, MaxDescriptorBytes)
	if err != nil || strictDecode(raw, &s) != nil || s.SchemaVersion != "kubeorch.backup-schedule.v1" || !validUUID(s.ScheduleID) || !absoluteLocal(s.SourceFile) || !absoluteLocal(s.KeyFile) || !realAncestors(s.OutputDirectory) || s.IntervalMinutes < 60 || s.IntervalMinutes > 10080 || s.RetainCopies < 1 || s.RetainCopies > 32 {
		return s, nil, ErrInvalid
	}
	info, err := os.Stat(s.OutputDirectory)
	if err != nil || !privateFile(s.OutputDirectory, info) {
		return s, nil, ErrInvalid
	}
	if _, err = ReadSource(s.SourceFile); err != nil {
		return s, nil, err
	}
	if _, err = ReadBackupKey(s.KeyFile); err != nil {
		return s, nil, err
	}
	return s, raw, nil
}
func scheduleResult(s Schedule, now time.Time, state string) ScheduleResult {
	interval := int64(s.IntervalMinutes * 60)
	return ScheduleResult{SchemaVersion: "kubeorch.backup-schedule-result.v1", ScheduleID: s.ScheduleID, Enabled: s.Enabled, State: state, NextDue: time.Unix((now.Unix()/interval+1)*interval, 0).UTC()}
}
func ValidateSchedule(file string) (ScheduleResult, error) {
	s, _, err := readSchedule(file)
	if err != nil {
		return ScheduleResult{}, err
	}
	state := "ready"
	if !s.Enabled {
		state = "disabled"
	}
	return scheduleResult(s, time.Now(), state), nil
}
func RunOnce(ctx context.Context, file string) (ScheduleResult, error) {
	return runOnce(ctx, file, time.Now(), nil)
}
func runOnce(ctx context.Context, file string, now time.Time, provided Runner) (ScheduleResult, error) {
	s, raw, err := readSchedule(file)
	if err != nil {
		return ScheduleResult{}, err
	}
	if !s.Enabled {
		return scheduleResult(s, now, "disabled"), nil
	}
	statePath := filepath.Join(s.OutputDirectory, ".kubeorch-schedule-"+s.ScheduleID+".json")
	lock, err := sourceLock(statePath)
	if err != nil {
		return ScheduleResult{}, err
	}
	defer lock.Unlock()
	canonical, _ := json.Marshal(s)
	state := scheduleState{SchemaVersion: "kubeorch.backup-schedule-state.v1", ScheduleID: s.ScheduleID, PlanSHA256: digest(canonical), State: "idle", Receipts: []BackupReceipt{}}
	if _, err = os.Lstat(statePath); err == nil {
		old, readErr := readPrivate(statePath, MaxDescriptorBytes)
		if readErr != nil || strictDecode(old, &state) != nil || state.SchemaVersion != "kubeorch.backup-schedule-state.v1" || state.ScheduleID != s.ScheduleID || state.PlanSHA256 != digest(canonical) || state.LastCompletedSlot < 0 || state.RunningSlot < 0 || len(state.Receipts) > 33 {
			return ScheduleResult{}, ErrInvalid
		}
	} else if !os.IsNotExist(err) {
		return ScheduleResult{}, ErrInvalid
	}
	if state.RunningSlot != 0 || state.State == "running" || state.State == "unknown" {
		return ScheduleResult{}, ErrBusy
	}
	if (state.State != "idle" && state.State != "completed") || len(state.Receipts) > s.RetainCopies {
		return ScheduleResult{}, ErrBusy
	}
	interval := int64(s.IntervalMinutes * 60)
	slot := now.Unix() / interval
	if slot <= state.LastCompletedSlot {
		return scheduleResult(s, now, "notDue"), nil
	}
	filename := fmt.Sprintf("kubeorch-%s-%d.kob", s.ScheduleID, slot)
	output := filepath.Join(s.OutputDirectory, filename)
	if !absent(output) {
		return ScheduleResult{}, ErrBusy
	}
	state.RunningSlot = slot
	state.State = "running"
	save := func() error {
		data, _ := json.MarshalIndent(state, "", "  ")
		return atomicState(statePath, append(data, '\n'))
	}
	if save() != nil {
		return ScheduleResult{}, ErrInvalid
	}
	// The running receipt remains unresolved if create/cancellation cannot prove
	// success. Advancing the wall clock never authorizes another attempt.
	result, err := create(ctx, s.SourceFile, s.KeyFile, output, provided)
	if err != nil {
		state.State = "unknown"
		_ = save()
		return ScheduleResult{}, err
	}
	again, readErr := readPrivate(file, MaxDescriptorBytes)
	if readErr != nil || digest(raw) != digest(again) {
		state.State = "unknown"
		_ = save()
		return ScheduleResult{}, ErrBusy
	}
	state.LastCompletedSlot = slot
	state.RunningSlot = 0
	state.State = "completed"
	state.Receipts = append(state.Receipts, BackupReceipt{slot, result.BackupID, filename, result.BundleSHA256})
	if save() != nil {
		return ScheduleResult{}, ErrInvalid
	}
	for len(state.Receipts) > s.RetainCopies {
		old := state.Receipts[0]
		expected := fmt.Sprintf("kubeorch-%s-%d.kob", s.ScheduleID, old.Slot)
		if old.Filename != expected || !validUUID(old.BackupID) || !hex64.MatchString(old.SHA256) || old.Slot < 1 || old.Slot >= slot {
			state.State = "unknown"
			state.RunningSlot = slot
			_ = save()
			return ScheduleResult{}, ErrInvalid
		}
		path := filepath.Join(s.OutputDirectory, expected)
		verified, verifyErr := Verify(path, s.KeyFile)
		if verifyErr != nil || verified.BackupID != old.BackupID || verified.BundleSHA256 != old.SHA256 {
			state.State = "unknown"
			state.RunningSlot = slot
			_ = save()
			return ScheduleResult{}, ErrInvalid
		}
		if os.Remove(path) != nil {
			state.State = "unknown"
			state.RunningSlot = slot
			_ = save()
			return ScheduleResult{}, ErrInvalid
		}
		state.Receipts = state.Receipts[1:]
		if save() != nil {
			return ScheduleResult{}, ErrInvalid
		}
	}
	completed := scheduleResult(s, now, "completed")
	completed.Backup = &result
	return completed, nil
}
