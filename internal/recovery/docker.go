package recovery

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type Runner interface {
	Run(context.Context, []string, io.Reader, io.Writer) error
}
type DockerRunner struct {
	Host            string
	ConfigDirectory string
}

func (d DockerRunner) Run(ctx context.Context, args []string, input io.Reader, output io.Writer) error {
	if !validDockerHost(d.Host) || !realAncestors(d.ConfigDirectory) {
		return ErrDocker
	}
	command := exec.CommandContext(ctx, "docker", append([]string{"--host", d.Host}, args...)...)
	command.Stdin = input
	command.Stdout = output
	command.Stderr = io.Discard
	for _, item := range os.Environ() {
		key, _, _ := strings.Cut(item, "=")
		if !strings.HasPrefix(key, "DOCKER_") {
			command.Env = append(command.Env, item)
		}
	}
	command.Env = append(command.Env, "DOCKER_CONFIG="+d.ConfigDirectory)
	if command.Run() != nil {
		return ErrDocker
	}
	return nil
}

type limitWriter struct {
	dst       io.Writer
	remaining int64
}

func (w *limitWriter) Write(raw []byte) (int, error) {
	if int64(len(raw)) > w.remaining {
		return 0, ErrInvalid
	}
	n, err := w.dst.Write(raw)
	w.remaining -= int64(n)
	return n, err
}
func dockerJSON(ctx context.Context, r Runner, args []string, out any) error {
	var b bytes.Buffer
	if r.Run(ctx, args, nil, &limitWriter{&b, 1 << 20}) != nil || json.Unmarshal(b.Bytes(), out) != nil {
		return ErrDocker
	}
	return nil
}

type containerState struct {
	ID    string `json:"Id"`
	Image string
	State struct {
		Status                                       string
		Running, Paused, Restarting, Dead, OOMKilled bool
		ExitCode                                     int
		Error, StartedAt, FinishedAt                 string
	}
	Config struct {
		Cmd, Entrypoint, Env []string
		Labels               map[string]string
	}
	Mounts []struct {
		Type, Name, Destination string
		RW                      bool
	}
}
type imageState struct {
	ID               string `json:"Id"`
	Os, Architecture string
	RepoDigests      []string
	Config           struct{ Env []string }
}
type volumeState struct {
	Name, Driver    string
	Labels, Options map[string]string
}

func image(ctx context.Context, r Runner, id, digest, version string) (string, error) {
	var rows []imageState
	if dockerJSON(ctx, r, []string{"image", "inspect", id}, &rows) != nil || len(rows) != 1 {
		return "", ErrDocker
	}
	v := rows[0]
	if v.ID != id || v.Os != "linux" || (v.Architecture != "amd64" && v.Architecture != "arm64") {
		return "", ErrInvalid
	}
	major, actual := "", ""
	for _, item := range v.Config.Env {
		if strings.HasPrefix(item, "MONGO_MAJOR=") {
			major = strings.TrimPrefix(item, "MONGO_MAJOR=")
		}
		if strings.HasPrefix(item, "MONGO_VERSION=") {
			actual = strings.TrimPrefix(item, "MONGO_VERSION=")
		}
	}
	if major != "8.0" || actual != version {
		return "", ErrInvalid
	}
	found := false
	for _, ref := range v.RepoDigests {
		if ref == "mongo@"+digest || ref == "docker.io/library/mongo@"+digest {
			found = true
		}
	}
	if !found {
		return "", ErrInvalid
	}
	return v.Os + "/" + v.Architecture, nil
}
func inspectSource(ctx context.Context, r Runner, s Source) (containerState, string, error) {
	var rows []containerState
	if dockerJSON(ctx, r, []string{"container", "inspect", s.ContainerID}, &rows) != nil || len(rows) != 1 {
		return containerState{}, "", ErrDocker
	}
	v := rows[0]
	if v.ID != s.ContainerID || v.Image != s.MongoImageID || v.State.Status != "exited" || v.State.Running || v.State.Paused || v.State.Restarting || v.State.Dead || v.State.OOMKilled || v.State.ExitCode != 0 || v.State.Error != "" || len(v.Config.Cmd) != 1 || v.Config.Cmd[0] != "mongod" || len(v.Config.Entrypoint) != 1 || v.Config.Entrypoint[0] != "docker-entrypoint.sh" {
		return v, "", ErrInvalid
	}
	for _, item := range v.Config.Env {
		key, value, _ := strings.Cut(item, "=")
		if value != "" && (strings.HasPrefix(key, "MONGO_INITDB_ROOT_") || key == "MONGOD_CONFIG" || key == "MONGO_REPLICA_SET") {
			return v, "", ErrInvalid
		}
	}
	if _, err := time.Parse(time.RFC3339Nano, v.State.FinishedAt); err != nil {
		return v, "", ErrInvalid
	}
	if len(v.Mounts) != 2 {
		return v, "", ErrInvalid
	}
	seen := map[string]bool{}
	for _, mount := range v.Mounts {
		expected := s.DataVolume
		if mount.Destination == "/data/configdb" {
			expected = s.ConfigVolume
		} else if mount.Destination != "/data/db" {
			return v, "", ErrInvalid
		}
		if mount.Type != "volume" || mount.Name != expected || !mount.RW || seen[mount.Destination] {
			return v, "", ErrInvalid
		}
		seen[mount.Destination] = true
	}
	for _, name := range []string{s.DataVolume, s.ConfigVolume} {
		var volumes []volumeState
		if dockerJSON(ctx, r, []string{"volume", "inspect", name}, &volumes) != nil || len(volumes) != 1 || volumes[0].Name != name || volumes[0].Driver != "local" || len(volumes[0].Options) != 0 {
			return v, "", ErrInvalid
		}
	}
	var listing bytes.Buffer
	if r.Run(ctx, []string{"container", "ls", "--all", "--quiet", "--no-trunc"}, nil, &limitWriter{&listing, 1 << 20}) != nil {
		return v, "", ErrDocker
	}
	ids := strings.Fields(listing.String())
	if len(ids) > 512 {
		return v, "", ErrInvalid
	}
	if len(ids) > 0 {
		for _, id := range ids {
			if !hex64.MatchString(id) {
				return v, "", ErrInvalid
			}
		}
		var all []containerState
		if dockerJSON(ctx, r, append([]string{"container", "inspect"}, ids...), &all) != nil {
			return v, "", ErrDocker
		}
		for _, other := range all {
			if other.ID == s.ContainerID {
				continue
			}
			for _, mount := range other.Mounts {
				if mount.Name == s.DataVolume || mount.Name == s.ConfigVolume {
					return v, "", ErrInvalid
				}
			}
		}
	}
	platform, err := image(ctx, r, s.MongoImageID, s.MongoImageDigest, s.MongoVersion)
	return v, platform, err
}
func helperArgs(imageID, name, operation, id, volume string, readOnly bool, uid, gid int) []string {
	mount := "type=volume,src=" + volume + ",dst=/snapshot"
	if readOnly {
		mount += ",readonly"
	}
	return []string{"container", "run", "--rm", "--pull", "never", "--name", name, "--label", "io.kubeorch.recovery.operation=" + operation, "--label", "io.kubeorch.recovery.id=" + id, "--network", "none", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--user", fmt.Sprintf("%d:%d", uid, gid), "--mount", mount, "--entrypoint", "tar", imageID}
}
func captureVolume(ctx context.Context, r Runner, s Source, volume, name, id, output string) (Member, error) {
	f, err := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return Member{}, ErrInvalid
	}
	if Protect(output, false) != nil {
		_ = f.Close()
		return Member{}, ErrInvalid
	}
	args := helperArgs(s.MongoImageID, "kubeorch-backup-"+id+"-"+name, "backup", id, volume, true, s.ArchiveUID, s.ArchiveGID)
	args = append(args, "-C", "/snapshot", "-czf", "-", ".")
	runErr := r.Run(ctx, args, nil, &limitWriter{f, MaxBundleBytes})
	syncErr := f.Sync()
	closeErr := f.Close()
	if runErr != nil || syncErr != nil || closeErr != nil || validateVolumeArchive(output) != nil {
		return Member{}, ErrDocker
	}
	return fileMember("mongo/"+name+".tar.gz", output)
}
func fileMember(name, file string) (Member, error) {
	f, err := os.Open(file)
	if err != nil {
		return Member{}, ErrInvalid
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return Member{}, ErrInvalid
	}
	sum := newDigestWriter()
	limit := MaxBundleBytes
	if name == "bundle" {
		limit += 1 << 20
	}
	n, err := io.Copy(sum, io.LimitReader(f, limit+1))
	if err != nil || n != info.Size() || n > limit {
		return Member{}, ErrInvalid
	}
	return Member{name, n, sum.String()}, nil
}
func createVolume(ctx context.Context, r Runner, name, id, claim string) error {
	if volumeAbsent(ctx, r, name) != nil {
		return ErrTarget
	}
	if r.Run(ctx, []string{"volume", "create", "--driver", "local", "--label", "io.kubeorch.recovery.id=" + id, "--label", "io.kubeorch.recovery.claim=" + claim, "--label", "io.kubeorch.recovery.profile=" + Profile, name}, nil, io.Discard) != nil {
		return ErrDocker
	}
	return verifyVolumeClaim(ctx, r, name, id, claim)
}
func verifyVolumeClaim(ctx context.Context, r Runner, name, id, claim string) error {
	var rows []volumeState
	if dockerJSON(ctx, r, []string{"volume", "inspect", name}, &rows) != nil || len(rows) != 1 || rows[0].Name != name || rows[0].Driver != "local" || len(rows[0].Options) != 0 || rows[0].Labels["io.kubeorch.recovery.id"] != id || rows[0].Labels["io.kubeorch.recovery.claim"] != claim || rows[0].Labels["io.kubeorch.recovery.profile"] != Profile {
		return ErrTarget
	}
	return nil
}

func volumeAbsent(ctx context.Context, r Runner, name string) error {
	var listing bytes.Buffer
	if r.Run(ctx, []string{"volume", "ls", "--quiet", "--filter", "name=^" + name + "$"}, nil, &limitWriter{&listing, 1 << 20}) != nil {
		return ErrDocker
	}
	if strings.TrimSpace(listing.String()) != "" {
		return ErrTarget
	}
	return nil
}
func restoreVolume(ctx context.Context, r Runner, m Manifest, file, name, id string) error {
	f, err := os.Open(file)
	if err != nil {
		return ErrInvalid
	}
	defer f.Close()
	args := helperArgs(m.MongoImageID, "kubeorch-restore-"+id+"-"+strings.TrimPrefix(filepath.Base(file), "mongo-"), "restore", id, name, false, 0, 0)
	args = append(args[:2], append([]string{"--interactive"}, args[2:]...)...)
	args = append(args, "-C", "/snapshot", "--no-same-owner", "--no-same-permissions", "-xzf", "-")
	return r.Run(ctx, args, f, io.Discard)
}
