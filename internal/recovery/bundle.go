package recovery

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/gofrs/flock"
	"hash"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"time"
)

type digestWriter struct{ hash.Hash }

func newDigestWriter() *digestWriter   { return &digestWriter{sha256.New()} }
func (w *digestWriter) String() string { return hex.EncodeToString(w.Sum(nil)) }

type preparedBundle struct {
	manifest  Manifest
	files     map[string]string
	directory string
	hash      string
}

func cleanup(directory string) {
	if !realAncestors(directory) || !stringsPrefix(filepath.Base(directory), "kubeorch-recovery-") {
		return
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := filepath.Join(directory, entry.Name())
		info, err := os.Lstat(name)
		if err == nil && info.Mode().IsRegular() && !isReparse(name, info) {
			_ = os.Remove(name)
		}
	}
	_ = os.Remove(filepath.Join(directory, "docker", "config.json"))
	_ = os.Remove(filepath.Join(directory, "docker"))
	_ = os.Remove(directory)
}
func stringsPrefix(v, prefix string) bool { return len(v) >= len(prefix) && v[:len(prefix)] == prefix }
func runner(directory, host string) (Runner, error) {
	path := filepath.Join(directory, "docker")
	if os.Mkdir(path, 0700) != nil || Protect(path, true) != nil || writeNew(filepath.Join(path, "config.json"), []byte("{}\n")) != nil {
		return nil, ErrInvalid
	}
	return DockerRunner{host, path}, nil
}
func readConfigurations(s Source, key []byte) (map[string][]byte, error) {
	files := map[string][]byte{}
	var total int64
	var identities []os.FileInfo
	for _, file := range s.ConfigFiles {
		raw, err := readPrivate(file.Path, MaxConfigBytes)
		if err != nil {
			return nil, err
		}
		info, err := os.Stat(file.Path)
		if err != nil {
			return nil, ErrInvalid
		}
		for _, prior := range identities {
			if os.SameFile(info, prior) {
				return nil, ErrInvalid
			}
		}
		identities = append(identities, info)
		total += int64(len(raw))
		if total > MaxConfigTotal {
			return nil, ErrInvalid
		}
		files["config/"+file.Name] = raw
	}
	values, ok := coreEnvironment(files["config/core.env"])
	if !ok {
		return nil, ErrInvalid
	}
	coreKey, _ := hex.DecodeString(values["KUBEORCH_ENCRYPTION_KEY"])
	if bytes.Equal(coreKey, key) {
		return nil, ErrInvalid
	}
	return files, nil
}
func sourceLock(path string) (*flock.Flock, error) {
	lockPath := path + ".lock"
	if _, err := os.Lstat(lockPath); err == nil {
		if _, err = readPrivate(lockPath, MaxDescriptorBytes); err != nil {
			return nil, ErrInvalid
		}
	} else if !os.IsNotExist(err) {
		return nil, ErrInvalid
	}
	lock := flock.New(lockPath)
	ok, err := lock.TryLock()
	if err != nil || !ok {
		return nil, ErrBusy
	}
	if Protect(lockPath, false) != nil {
		_ = lock.Unlock()
		return nil, ErrInvalid
	}
	return lock, nil
}

func Create(ctx context.Context, sourcePath, keyPath, output string) (Result, error) {
	return create(ctx, sourcePath, keyPath, output, nil)
}
func create(ctx context.Context, sourcePath, keyPath, output string, provided Runner) (Result, error) {
	var result Result
	s, err := ReadSource(sourcePath)
	if err != nil || !absent(output) {
		return result, ErrInvalid
	}
	key, err := ReadBackupKey(keyPath)
	if err != nil {
		return result, err
	}
	configs, err := readConfigurations(s, key)
	if err != nil {
		return result, err
	}
	lock, err := sourceLock(sourcePath)
	if err != nil {
		return result, err
	}
	defer lock.Unlock()
	directory, err := privateTemp()
	if err != nil {
		return result, err
	}
	defer cleanup(directory)
	r := provided
	if r == nil {
		r, err = runner(directory, s.DockerHost)
		if err != nil {
			return result, err
		}
	}
	op, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	before, platform, err := inspectSource(op, r, s)
	if err != nil {
		return result, err
	}
	id, err := newID()
	if err != nil {
		return result, err
	}
	m := Manifest{SchemaVersion: "kubeorch.recovery-bundle.v1", Profile: Profile, BackupID: id, CreatedAt: time.Now().UTC(), SourceContainerID: s.ContainerID, MongoImageID: s.MongoImageID, MongoImageDigest: s.MongoImageDigest, MongoVersion: s.MongoVersion, Platform: platform, DataVolume: s.DataVolume, ConfigVolume: s.ConfigVolume, Members: []Member{}}
	paths := map[string]string{}
	for name, raw := range configs {
		target := filepath.Join(directory, filepath.Base(name))
		if writeNew(target, raw) != nil {
			return result, ErrInvalid
		}
		paths[name] = target
		m.Members = append(m.Members, Member{name, int64(len(raw)), digest(raw)})
	}
	for _, volume := range []struct{ name, volume string }{{"data", s.DataVolume}, {"config", s.ConfigVolume}} {
		file := filepath.Join(directory, "mongo-"+volume.name+".tar.gz")
		member, err := captureVolume(op, r, s, volume.volume, volume.name, id, file)
		if err != nil {
			return result, err
		}
		m.Members = append(m.Members, member)
		paths[member.Name] = file
	}
	after, afterPlatform, err := inspectSource(op, r, s)
	if err != nil || !reflect.DeepEqual(before, after) || platform != afterPlatform {
		return result, ErrInvalid
	}
	again, err := ReadSource(sourcePath)
	if err != nil || !reflect.DeepEqual(s, again) {
		return result, ErrInvalid
	}
	current, err := readConfigurations(s, key)
	if err != nil || !reflect.DeepEqual(configs, current) {
		return result, ErrInvalid
	}
	sort.Slice(m.Members, func(i, j int) bool { return m.Members[i].Name < m.Members[j].Name })
	if !m.Valid() {
		return result, ErrInvalid
	}
	manifest, err := json.Marshal(m)
	if err != nil || int64(len(manifest)) > MaxDescriptorBytes {
		return result, ErrInvalid
	}
	file, err := os.CreateTemp(filepath.Dir(output), ".kubeorch-backup-")
	if err != nil {
		return result, ErrInvalid
	}
	temporary := file.Name()
	defer os.Remove(temporary)
	if Protect(temporary, false) != nil {
		_ = file.Close()
		return result, ErrInvalid
	}
	input, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		tw := tar.NewWriter(writer)
		e := tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0600, Typeflag: tar.TypeReg, Size: int64(len(manifest))})
		if e == nil {
			_, e = tw.Write(manifest)
		}
		for _, member := range m.Members {
			if e == nil {
				e = writeTarFile(tw, member.Name, paths[member.Name], member.Bytes)
			}
		}
		if e == nil {
			e = tw.Close()
		}
		_ = writer.CloseWithError(e)
		done <- e
	}()
	err = encryptStream(file, input, key)
	_ = input.CloseWithError(err)
	tarErr := <-done
	syncErr := file.Sync()
	closeErr := file.Close()
	if err != nil || tarErr != nil || syncErr != nil || closeErr != nil || op.Err() != nil {
		return result, ErrInvalid
	}
	if !absent(output) {
		return result, ErrTarget
	}
	if os.Link(temporary, output) != nil {
		return result, ErrTarget
	}
	if os.Remove(temporary) != nil {
		return result, ErrInvalid
	}
	if Protect(output, false) != nil {
		return result, ErrInvalid
	}
	member, err := fileMember("bundle", output)
	if err != nil {
		return result, err
	}
	result = manifestResult(m)
	result.BundleSHA256 = member.SHA256
	result.State = "created"
	return result, nil
}
func manifestResult(m Manifest) Result {
	return Result{SchemaVersion: "kubeorch.recovery-result.v1", BackupID: m.BackupID, Profile: m.Profile, MongoImageID: m.MongoImageID, MongoVersion: m.MongoVersion, Platform: m.Platform, ConfigFiles: len(m.Members) - 2, State: "verified"}
}
func loadBundle(input, keyPath string) (*preparedBundle, error) {
	key, err := ReadBackupKey(keyPath)
	if err != nil {
		return nil, err
	}
	if !absoluteLocal(input) || !realAncestors(filepath.Dir(input)) {
		return nil, ErrInvalid
	}
	info, err := os.Lstat(input)
	if err != nil || !info.Mode().IsRegular() || isReparse(input, info) || info.Size() < 1 || info.Size() > MaxBundleBytes+(1<<20) {
		return nil, ErrInvalid
	}
	source, err := os.Open(input)
	if err != nil {
		return nil, ErrInvalid
	}
	defer source.Close()
	opened, err := source.Stat()
	if err != nil || !os.SameFile(info, opened) || !singleLink(source, opened) || !privateFile(input, opened) {
		return nil, ErrInvalid
	}
	directory, err := privateTemp()
	if err != nil {
		return nil, err
	}
	successful := false
	defer func() {
		if !successful {
			cleanup(directory)
		}
	}()
	payload := filepath.Join(directory, "payload.tar")
	out, err := os.OpenFile(payload, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil || Protect(payload, false) != nil {
		if out != nil {
			_ = out.Close()
		}
		return nil, ErrInvalid
	}
	sum := newDigestWriter()
	err = decryptStream(out, io.TeeReader(source, sum), key)
	closeErr := out.Close()
	if err != nil || closeErr != nil {
		return nil, ErrInvalid
	}
	f, err := os.Open(payload)
	if err != nil {
		return nil, ErrInvalid
	}
	defer f.Close()
	tr := tar.NewReader(f)
	head, err := tr.Next()
	if err != nil || head.Name != "manifest.json" || head.Typeflag != tar.TypeReg || head.Size < 1 || head.Size > MaxDescriptorBytes {
		return nil, ErrInvalid
	}
	raw, err := io.ReadAll(io.LimitReader(tr, MaxDescriptorBytes+1))
	if err != nil {
		return nil, ErrInvalid
	}
	var m Manifest
	if strictDecode(raw, &m) != nil || !m.Valid() {
		return nil, ErrInvalid
	}
	bundle := &preparedBundle{manifest: m, directory: directory, files: map[string]string{}, hash: sum.String()}
	expected := map[string]Member{}
	for _, member := range m.Members {
		expected[member.Name] = member
	}
	var total int64
	for {
		head, err = tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil || head.Typeflag != tar.TypeReg {
			return nil, ErrInvalid
		}
		member, ok := expected[head.Name]
		if !ok || bundle.files[head.Name] != "" || member.Bytes != head.Size {
			return nil, ErrInvalid
		}
		total += head.Size
		if total > MaxBundleBytes {
			return nil, ErrInvalid
		}
		destination := filepath.Join(directory, "member-"+fmtIndex(len(bundle.files)))
		memberFile, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return nil, ErrInvalid
		}
		if Protect(destination, false) != nil {
			_ = memberFile.Close()
			return nil, ErrInvalid
		}
		hash := newDigestWriter()
		n, copyErr := io.Copy(io.MultiWriter(memberFile, hash), tr)
		closeErr := memberFile.Close()
		if copyErr != nil || closeErr != nil || n != member.Bytes || hash.String() != member.SHA256 {
			return nil, ErrInvalid
		}
		bundle.files[head.Name] = destination
	}
	if len(bundle.files) != len(expected) {
		return nil, ErrInvalid
	}
	tail, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || len(tail) > 4096 || len(bytes.Trim(tail, "\x00")) != 0 {
		return nil, ErrInvalid
	}
	for _, name := range []string{"mongo/data.tar.gz", "mongo/config.tar.gz"} {
		if validateVolumeArchive(bundle.files[name]) != nil {
			return nil, ErrInvalid
		}
	}
	core, err := readPrivate(bundle.files["config/core.env"], 64<<10)
	if err != nil || !ValidCoreEnvironment(string(core)) {
		return nil, ErrInvalid
	}
	successful = true
	return bundle, nil
}
func fmtIndex(n int) string {
	const digits = "0123456789"
	if n < 10 {
		return "0" + string(digits[n])
	}
	return string(digits[n/10]) + string(digits[n%10])
}
func Verify(input, keyPath string) (Result, error) {
	bundle, err := loadBundle(input, keyPath)
	if err != nil {
		return Result{}, err
	}
	defer cleanup(bundle.directory)
	result := manifestResult(bundle.manifest)
	result.BundleSHA256 = bundle.hash
	return result, nil
}
