package readonlymcp

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// NewStdioTransport preserves the SDK protocol while rejecting ambiguous JSON
// frames before its decoder can discard duplicate object keys.
func NewStdioTransport() mcp.Transport {
	return &mcp.IOTransport{
		Reader:        &validatedFrameReader{ReadCloser: os.Stdin, reader: bufio.NewReaderSize(os.Stdin, MaxInputBytes+1)},
		Writer:        stdoutWriter{Writer: os.Stdout},
		MaxLineLength: MaxInputBytes,
	}
}

type stdoutWriter struct{ io.Writer }

func (stdoutWriter) Close() error { return nil }

type validatedFrameReader struct {
	io.ReadCloser
	reader  *bufio.Reader
	pending []byte
}

func (reader *validatedFrameReader) Read(target []byte) (int, error) {
	if len(reader.pending) == 0 {
		frame, err := reader.reader.ReadSlice('\n')
		if err != nil && err != io.EOF || len(bytes.TrimSuffix(frame, []byte{'\n'})) > MaxInputBytes {
			return 0, errors.New("invalid or oversized MCP protocol frame")
		}
		if len(frame) == 0 && err == io.EOF {
			return 0, io.EOF
		}
		if !validJSONStructure(frame, true) {
			return 0, errors.New("invalid or ambiguous MCP protocol frame")
		}
		reader.pending = append(reader.pending[:0], frame...)
	}
	n := copy(target, reader.pending)
	reader.pending = reader.pending[n:]
	return n, nil
}
