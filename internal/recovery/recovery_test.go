package recovery

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"github.com/stretchr/testify/require"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func protected(t *testing.T, path string, raw []byte) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, raw, 0600))
	require.NoError(t, Protect(path, false))
}
func privateDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, Protect(dir, true))
	return dir
}
func envFixture() []byte {
	return []byte("KUBEORCH_JWT_SECRET=" + strings.Repeat("a1", 32) + "\nKUBEORCH_ENCRYPTION_KEY=" + strings.Repeat("b2", 32) + "\nKUBEORCH_INVITE_CODE=" + strings.Repeat("c3", 32) + "\nKUBEORCH_REGENERATE_INVITE_AFTER_SIGNUP=false\nKUBEORCH_MONGO_URI=mongodb://source:27017/private\n")
}
func volumeTar(t *testing.T, name string, kind byte) []byte {
	t.Helper()
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	tw := tar.NewWriter(gz)
	require.NoError(t, tw.WriteHeader(&tar.Header{Name: "./", Mode: 0700, Typeflag: tar.TypeDir}))
	raw := []byte("PRIVATE_DATABASE_PASSWORD fixture")
	header := &tar.Header{Name: name, Mode: 0600, Typeflag: kind, Size: int64(len(raw))}
	if kind != tar.TypeReg {
		header.Size = 0
		header.Linkname = "../foreign"
	}
	require.NoError(t, tw.WriteHeader(header))
	if kind == tar.TypeReg {
		_, err := tw.Write(raw)
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	return out.Bytes()
}

type fakeDocker struct {
	t           *testing.T
	source      Source
	container   containerState
	volumes     map[string]volumeState
	archive     []byte
	calls       [][]string
	mutate      bool
	failRestore bool
	raceVolume  bool
	restored    int
}

func fake(t *testing.T, s Source) *fakeDocker {
	f := &fakeDocker{t: t, source: s, volumes: map[string]volumeState{}, archive: volumeTar(t, "WiredTiger", tar.TypeReg)}
	f.container.ID = s.ContainerID
	f.container.Image = s.MongoImageID
	f.container.State.Status = "exited"
	f.container.State.StartedAt = "2026-10-16T00:00:00Z"
	f.container.State.FinishedAt = "2026-10-17T00:00:00Z"
	f.container.Config.Cmd = []string{"mongod"}
	f.container.Config.Entrypoint = []string{"docker-entrypoint.sh"}
	for _, v := range []struct{ name, dest string }{{s.DataVolume, "/data/db"}, {s.ConfigVolume, "/data/configdb"}} {
		f.container.Mounts = append(f.container.Mounts, struct {
			Type, Name, Destination string
			RW                      bool
		}{"volume", v.name, v.dest, true})
		f.volumes[v.name] = volumeState{Name: v.name, Driver: "local", Labels: map[string]string{}, Options: map[string]string{}}
	}
	return f
}
func (f *fakeDocker) Run(ctx context.Context, args []string, input io.Reader, output io.Writer) error {
	f.calls = append(f.calls, append([]string{}, args...))
	if ctx.Err() != nil {
		return ErrDocker
	}
	encode := func(v any) error { return json.NewEncoder(output).Encode(v) }
	switch strings.Join(args[:2], " ") {
	case "container inspect":
		return encode([]containerState{f.container})
	case "container ls":
		_, err := io.WriteString(output, f.source.ContainerID+"\n")
		return err
	case "image inspect":
		v := imageState{ID: f.source.MongoImageID, Os: "linux", Architecture: "amd64", RepoDigests: []string{"mongo@" + f.source.MongoImageDigest}}
		v.Config.Env = []string{"MONGO_MAJOR=8.0", "MONGO_VERSION=" + f.source.MongoVersion}
		return encode([]imageState{v})
	case "volume inspect":
		v, ok := f.volumes[args[2]]
		if !ok {
			return errors.New("not found")
		}
		return encode([]volumeState{v})
	case "volume ls":
		name := strings.TrimSuffix(strings.TrimPrefix(args[len(args)-1], "name=^"), "$")
		if _, found := f.volumes[name]; found {
			_, err := io.WriteString(output, name+"\n")
			return err
		}
		return nil
	case "volume create":
		name := args[len(args)-1]
		labels := map[string]string{}
		for i := range args {
			if args[i] == "--label" {
				k, v, _ := strings.Cut(args[i+1], "=")
				labels[k] = v
			}
		}
		if f.raceVolume {
			labels["io.kubeorch.recovery.claim"] = "foreign-concurrent-claim"
		}
		f.volumes[name] = volumeState{Name: name, Driver: "local", Labels: labels, Options: map[string]string{}}
		return nil
	case "container run":
		joined := strings.Join(args, " ")
		require.Contains(f.t, joined, "--pull never")
		require.Contains(f.t, joined, "--network none")
		require.Contains(f.t, joined, "--read-only")
		require.Contains(f.t, joined, "--cap-drop ALL")
		require.Contains(f.t, joined, "--security-opt no-new-privileges")
		require.Contains(f.t, joined, f.source.MongoImageID)
		if strings.Contains(joined, " -czf ") {
			require.Contains(f.t, joined, ",readonly")
			_, err := output.Write(f.archive)
			if f.mutate {
				f.container.State.StartedAt = "2026-10-17T01:00:00Z"
			}
			return err
		}
		require.NotContains(f.t, joined, ",readonly")
		require.Contains(f.t, joined, "--interactive")
		if f.failRestore {
			return ErrDocker
		}
		raw, err := io.ReadAll(input)
		require.NoError(f.t, err)
		require.Equal(f.t, f.archive, raw)
		f.restored++
		return nil
	}
	return ErrDocker
}
func sourceFixture(t *testing.T) (string, string, string, Source, *fakeDocker) {
	t.Helper()
	dir := privateDir(t)
	config := filepath.Join(dir, "core.env")
	protected(t, config, envFixture())
	key := filepath.Join(dir, "backup.key")
	protected(t, key, bytes.Repeat([]byte{0x41}, 32))
	s := Source{SchemaVersion: "kubeorch.recovery-source.v1", Profile: Profile, DockerHost: "unix:///var/run/docker.sock", ContainerID: strings.Repeat("a", 64), MongoImageID: "sha256:" + strings.Repeat("b", 64), MongoImageDigest: "sha256:" + strings.Repeat("c", 64), MongoVersion: "8.0.29", DataVolume: "source-data", ConfigVolume: "source-config", ArchiveUID: 999, ArchiveGID: 999, CleanShutdownAttested: true, ConfigFiles: []ConfigFile{{"core.env", config}}}
	path := filepath.Join(dir, "source.json")
	raw, _ := json.Marshal(s)
	protected(t, path, raw)
	return dir, path, key, s, fake(t, s)
}

func TestCreateVerifyAndFreshRestorePreservePrivateSnapshot(t *testing.T) {
	dir, source, key, s, docker := sourceFixture(t)
	output := filepath.Join(dir, "snapshot.kob")
	result, err := create(t.Context(), source, key, output, docker)
	require.NoError(t, err)
	require.Equal(t, "created", result.State)
	ciphertext, err := os.ReadFile(output)
	require.NoError(t, err)
	require.NotContains(t, string(ciphertext), "PRIVATE_DATABASE_PASSWORD")
	require.NotContains(t, string(ciphertext), string(envFixture()))
	verified, err := Verify(output, key)
	require.NoError(t, err)
	require.Equal(t, result.BackupID, verified.BackupID)
	require.Equal(t, result.BundleSHA256, verified.BundleSHA256)
	target := filepath.Join(dir, "fresh")
	restored, err := restore(t.Context(), RestoreOptions{Input: output, KeyFile: key, Target: target, TargetID: "11111111-2222-4333-8444-555555555555", ExpectedMongoImage: s.MongoImageID, DockerHost: s.DockerHost}, docker)
	require.NoError(t, err)
	require.Equal(t, 2, docker.restored)
	require.Equal(t, "prepared", restored.State)
	actual, err := os.ReadFile(filepath.Join(target, "config", "core.env"))
	require.NoError(t, err)
	require.Equal(t, envFixture(), actual)
	state, err := readPrivate(filepath.Join(target, "recovery-state.json"), MaxDescriptorBytes)
	require.NoError(t, err)
	require.Contains(t, string(state), `"servicesStarted": false`)
	require.Contains(t, string(state), `"state": "prepared"`)
	for _, call := range docker.calls {
		require.NotContains(t, strings.Join(call, " "), "container start")
		require.NotContains(t, strings.Join(call, " "), "container stop")
	}
}
func TestEncryptionAuthenticatesChunkOrderFinalMarkerAndWholeInput(t *testing.T) {
	key := bytes.Repeat([]byte{0x32}, 32)
	plain := bytes.Repeat([]byte("private"), chunkBytes/7+80)
	var sealed bytes.Buffer
	require.NoError(t, encryptStream(&sealed, bytes.NewReader(plain), key))
	var out bytes.Buffer
	require.NoError(t, decryptStream(&out, bytes.NewReader(sealed.Bytes()), key))
	require.Equal(t, plain, out.Bytes())
	for _, body := range [][]byte{sealed.Bytes()[:sealed.Len()-1], append(append([]byte{}, sealed.Bytes()...), 0)} {
		require.Error(t, decryptStream(io.Discard, bytes.NewReader(body), key))
	}
	wrong := append([]byte{}, key...)
	wrong[0]++
	require.Error(t, decryptStream(io.Discard, bytes.NewReader(sealed.Bytes()), wrong))
	tampered := append([]byte{}, sealed.Bytes()...)
	tampered[len(tampered)/2] ^= 1
	require.Error(t, decryptStream(io.Discard, bytes.NewReader(tampered), key))
}
func TestUntrustedDescriptorsArchivesAndPrivatePathsFailClosed(t *testing.T) {
	dir, path, key, s, docker := sourceFixture(t)
	original, err := os.ReadFile(path)
	require.NoError(t, err)
	for _, raw := range [][]byte{bytes.Replace(original, []byte(`"profile":`), []byte(`"profile":"x","profile":`), 1), bytes.Replace(original, []byte(`"containerId":`), []byte(`"ContainerId":`), 1), append(original, []byte(` {}`)...), bytes.Replace(original, []byte(`"archiveUid":999`), []byte(`"archiveUid":null`), 1)} {
		protected(t, path, raw)
		_, err := ReadSource(path)
		require.Error(t, err)
	}
	protected(t, path, original)
	hard := filepath.Join(dir, "hard-key")
	require.NoError(t, os.Link(key, hard))
	_, err = ReadBackupKey(hard)
	require.Error(t, err)
	require.NoError(t, os.Remove(hard))
	for _, entry := range []struct {
		name string
		kind byte
	}{{"../outside", tar.TypeReg}, {"link", tar.TypeSymlink}, {"hard", tar.TypeLink}, {"/absolute", tar.TypeReg}} {
		docker.archive = volumeTar(t, entry.name, entry.kind)
		_, err := create(t.Context(), path, key, filepath.Join(dir, "bad-"+string(entry.kind)), docker)
		require.Error(t, err)
	}
	require.Equal(t, s.ContainerID, docker.container.ID)
}
func TestRunningChangedSharedAndUncleanSourceNeverPublish(t *testing.T) {
	for _, mode := range []string{"running", "unclean", "changed", "wrong-mount", "replica"} {
		t.Run(mode, func(t *testing.T) {
			dir, path, key, _, docker := sourceFixture(t)
			switch mode {
			case "running":
				docker.container.State.Running = true
			case "unclean":
				docker.container.State.ExitCode = 137
			case "changed":
				docker.mutate = true
			case "wrong-mount":
				docker.container.Mounts[0].Name = "foreign"
			case "replica":
				docker.container.Config.Cmd = []string{"mongod", "--replSet", "rs0"}
			}
			output := filepath.Join(dir, "never.kob")
			_, err := create(t.Context(), path, key, output, docker)
			require.Error(t, err)
			_, err = os.Stat(output)
			require.True(t, os.IsNotExist(err))
		})
	}
}
func TestRestoreValidatesBeforeTargetWritesAndKeepsFailureRecord(t *testing.T) {
	dir, path, key, s, docker := sourceFixture(t)
	input := filepath.Join(dir, "snapshot.kob")
	_, err := create(t.Context(), path, key, input, docker)
	require.NoError(t, err)
	target := filepath.Join(dir, "target")
	o := RestoreOptions{Input: input, KeyFile: key, Target: target, TargetID: "11111111-2222-4333-8444-555555555555", ExpectedMongoImage: s.MongoImageID, DockerHost: s.DockerHost}
	wrong := filepath.Join(dir, "wrong.key")
	protected(t, wrong, bytes.Repeat([]byte{0x42}, 32))
	o.KeyFile = wrong
	_, err = restore(t.Context(), o, docker)
	require.Error(t, err)
	_, err = os.Stat(target)
	require.True(t, os.IsNotExist(err))
	o.KeyFile = key
	occupied := "kubeorch-recovery-" + o.TargetID + "-data"
	docker.volumes[occupied] = volumeState{Name: occupied, Driver: "local"}
	_, err = restore(t.Context(), o, docker)
	require.ErrorIs(t, err, ErrTarget)
	_, err = os.Stat(target)
	require.True(t, os.IsNotExist(err), "occupied volume must be refused before target writes")
	delete(docker.volumes, occupied)
	docker.failRestore = true
	_, err = restore(t.Context(), o, docker)
	require.Error(t, err)
	raw, err := os.ReadFile(filepath.Join(target, "recovery-state.json"))
	require.NoError(t, err)
	require.Contains(t, string(raw), `"state": "failed"`)
	require.Equal(t, 4, len(docker.volumes))
	_, err = restore(t.Context(), o, docker)
	require.ErrorIs(t, err, ErrTarget)
}
func TestConcurrentTargetVolumeCreationClaimCannotBeAdopted(t *testing.T) {
	dir, path, key, s, docker := sourceFixture(t)
	input := filepath.Join(dir, "snapshot.kob")
	_, err := create(t.Context(), path, key, input, docker)
	require.NoError(t, err)
	docker.raceVolume = true
	target := filepath.Join(dir, "concurrent-target")
	_, err = restore(t.Context(), RestoreOptions{Input: input, KeyFile: key, Target: target, TargetID: "11111111-2222-4333-8444-555555555555", ExpectedMongoImage: s.MongoImageID, DockerHost: s.DockerHost}, docker)
	require.ErrorIs(t, err, ErrTarget)
	require.Zero(t, docker.restored, "a volume created by another invocation must never receive archive input")
	raw, err := os.ReadFile(filepath.Join(target, "recovery-state.json"))
	require.NoError(t, err)
	require.Contains(t, string(raw), `"state": "failed"`)
}

func TestScheduleDisabledDuplicateDueUnknownAndOwnedRetention(t *testing.T) {
	dir, path, key, _, docker := sourceFixture(t)
	schedule := Schedule{SchemaVersion: "kubeorch.backup-schedule.v1", ScheduleID: "11111111-2222-4333-8444-555555555555", SourceFile: path, KeyFile: key, OutputDirectory: dir, IntervalMinutes: 60, RetainCopies: 1}
	file := filepath.Join(dir, "schedule.json")
	save := func() { raw, _ := json.Marshal(schedule); protected(t, file, raw) }
	save()
	now := time.Now()
	result, err := runOnce(t.Context(), file, now, docker)
	require.NoError(t, err)
	require.Equal(t, "disabled", result.State)
	require.Empty(t, docker.calls)
	schedule.Enabled = true
	save()
	result, err = runOnce(t.Context(), file, now, docker)
	require.NoError(t, err)
	require.Equal(t, "completed", result.State)
	calls := len(docker.calls)
	result, err = runOnce(t.Context(), file, now, docker)
	require.NoError(t, err)
	require.Equal(t, "notDue", result.State)
	require.Equal(t, calls, len(docker.calls))
	foreign := filepath.Join(dir, "unrelated.kob")
	protected(t, foreign, []byte("KEEP"))
	_, err = runOnce(t.Context(), file, now.Add(time.Hour), docker)
	require.NoError(t, err)
	raw, err := os.ReadFile(foreign)
	require.NoError(t, err)
	require.Equal(t, "KEEP", string(raw))
	matches, err := filepath.Glob(filepath.Join(dir, "kubeorch-"+schedule.ScheduleID+"-*.kob"))
	require.NoError(t, err)
	require.Len(t, matches, 1)
	docker.container.State.Running = true
	_, err = runOnce(t.Context(), file, now.Add(2*time.Hour), docker)
	require.Error(t, err)
	_, err = runOnce(t.Context(), file, now.Add(3*time.Hour), docker)
	require.ErrorIs(t, err, ErrBusy)
}
