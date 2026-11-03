package utils

import (
	"fmt"
	"os"
	"sync"
)

// Default log size limits for long-running deployments. 5 MiB is enough for
// weeks of normal operation; when it is exceeded the file is trimmed in place
// so no restart and no file-descriptor reopen is needed.
const (
	DefaultMaxLogBytes  = 5 * 1024 * 1024
	DefaultKeepLogBytes = 1 * 1024 * 1024
)

// RotatingFileWriter is a log sink with a hard size cap.
//
// Rotation MUST rewrite the same file (truncate + rewrite the tail) instead of
// renaming it: rename-based rotation leaves any process that already holds the
// fd writing into the renamed inode, which looks like "rotation works" while
// logs are actually being lost.
type RotatingFileWriter struct {
	mu      sync.Mutex
	path    string
	max     int64
	keep    int64
	file    *os.File
	written int64
}

// NewRotatingFileWriter opens (or creates) path for appending.
func NewRotatingFileWriter(path string) (*RotatingFileWriter, error) {
	return NewRotatingFileWriterSize(path, DefaultMaxLogBytes, DefaultKeepLogBytes)
}

// NewRotatingFileWriterSize opens path with explicit limits.
func NewRotatingFileWriterSize(path string, maxBytes, keepBytes int64) (*RotatingFileWriter, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxLogBytes
	}
	if keepBytes <= 0 || keepBytes >= maxBytes {
		keepBytes = maxBytes / 5
	}
	// O_RDWR (not O_WRONLY): rotation rewrites the file in place and therefore
	// has to read the tail back. With O_WRONLY the Read fails with EBADF and the
	// file would grow without bound.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o640)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return &RotatingFileWriter{
		path:    path,
		max:     maxBytes,
		keep:    keepBytes,
		file:    f,
		written: st.Size(),
	}, nil
}

// Write appends to the log, rotating first when the cap would be exceeded.
func (w *RotatingFileWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return 0, fmt.Errorf("logfile writer is closed")
	}
	if w.written+int64(len(p)) > w.max {
		if err := w.rotateLocked(); err != nil {
			// Never lose the log line because rotation failed, but make the
			// failure visible instead of silently growing forever.
			fmt.Fprintf(os.Stderr, "webscreen: log rotation failed for %s: %v\n", w.path, err)
		}
	}
	n, err := w.file.Write(p)
	w.written += int64(n)
	return n, err
}

// rotateLocked keeps the last keep bytes of the file, in place.
func (w *RotatingFileWriter) rotateLocked() error {
	if _, err := w.file.Seek(0, 0); err != nil {
		return err
	}
	// Read the whole file first: it is bounded by max+one write.
	buf := make([]byte, w.written)
	n, err := w.file.Read(buf)
	if err != nil && n == 0 {
		return err
	}
	buf = buf[:n]

	start := len(buf) - int(w.keep)
	if start < 0 {
		start = 0
	}
	// Drop the partial first line created by the cut.
	for start < len(buf) && buf[start] != '\n' {
		start++
	}
	if start < len(buf) {
		start++ // keep the newline out of the new head
	}
	tail := buf[start:]

	if err := w.file.Truncate(0); err != nil {
		return err
	}
	if _, err := w.file.Seek(0, 0); err != nil {
		return err
	}
	if len(tail) > 0 {
		if _, err := w.file.Write(tail); err != nil {
			return err
		}
	}
	if _, err := w.file.Seek(0, 2); err != nil {
		return err
	}
	w.written = int64(len(tail))
	return nil
}

// Close closes the underlying file.
func (w *RotatingFileWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	return err
}

// Path returns the log file path.
func (w *RotatingFileWriter) Path() string { return w.path }
