package recovery

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"io"
	"os"
	"path"
	"strings"
)

func safeTarName(name string) bool {
	if name == "." || name == "./" {
		return true
	}
	clean := strings.TrimSuffix(strings.TrimPrefix(name, "./"), "/")
	return clean == "." || clean != "" && clean == path.Clean(clean) && !strings.HasPrefix(clean, "/") && !strings.ContainsAny(clean, "\\:\x00") && clean != ".." && !strings.HasPrefix(clean, "../") && len(clean) <= 1024
}
func validateVolumeArchive(file string) error {
	f, err := os.Open(file)
	if err != nil {
		return ErrInvalid
	}
	defer f.Close()
	input := bufio.NewReader(f)
	gz, err := gzip.NewReader(input)
	if err != nil {
		return ErrInvalid
	}
	defer gz.Close()
	gz.Multistream(false)
	reader := tar.NewReader(gz)
	var total int64
	count := 0
	seen := map[string]bool{}
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil || !safeTarName(header.Name) || header.Size < 0 || header.Size > 4<<30 || header.Mode&07000 != 0 || (header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeDir) || (header.Name == "." || header.Name == "./") && header.Typeflag != tar.TypeDir {
			return ErrInvalid
		}
		count++
		name := strings.TrimSuffix(strings.TrimPrefix(header.Name, "./"), "/")
		if name == "" {
			name = "."
		}
		if seen[name] {
			return ErrInvalid
		}
		seen[name] = true
		total += header.Size
		if count > 65536 || total > 8<<30 {
			return ErrInvalid
		}
		if _, err = io.Copy(io.Discard, reader); err != nil {
			return ErrInvalid
		}
	}
	tail := make([]byte, 4096)
	padding := 0
	for {
		n, err := gz.Read(tail)
		padding += n
		if padding > 1<<20 {
			return ErrInvalid
		}
		for _, b := range tail[:n] {
			if b != 0 {
				return ErrInvalid
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return ErrInvalid
		}
	}
	if _, err = input.ReadByte(); err != io.EOF {
		return ErrInvalid
	}
	return nil
}
func writeTarFile(writer *tar.Writer, name, file string, size int64) error {
	if err := writer.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: size, Typeflag: tar.TypeReg}); err != nil {
		return ErrInvalid
	}
	f, err := os.Open(file)
	if err != nil {
		return ErrInvalid
	}
	defer f.Close()
	n, err := io.Copy(writer, io.LimitReader(f, size+1))
	if err != nil || n != size {
		return ErrInvalid
	}
	return nil
}
