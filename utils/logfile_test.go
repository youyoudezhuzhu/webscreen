package utils

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// logLine returns a fixed-width, complete log line for index i. Every line is
// exactly 66 bytes so that the tests can reason about where a rotation cut
// lands without depending on time or message content.
func logLine(i int) string {
	return fmt.Sprintf("line %05d: %s\n", i, strings.Repeat("x", 50))
}

// TestRotatingFileWriterRotatesInPlace is the core regression test for the log
// rotation requirement:
//
//   - once the size cap is exceeded the file is trimmed IN PLACE (same inode),
//     never renamed: a rename-based rotation leaves the already-open fd
//     writing into the renamed inode, which silently loses logs while looking
//     like it works;
//   - the newest part of the log is kept and the oldest part is dropped;
//   - the write that triggered the rotation is never lost;
//   - after rotation, new O_APPEND writes continue to land in the same file;
//   - the file stops growing instead of exceeding the cap forever.
func TestRotatingFileWriterRotatesInPlace(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")

	const (
		maxBytes  = 2048
		keepBytes = 512
		lines     = 200
	)

	w, err := NewRotatingFileWriterSize(path, maxBytes, keepBytes)
	if err != nil {
		t.Fatalf("NewRotatingFileWriterSize: %v", err)
	}
	defer w.Close()

	if w.Path() != path {
		t.Fatalf("Path() = %q, want %q", w.Path(), path)
	}

	before, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat log file: %v", err)
	}

	for i := 0; i < lines; i++ {
		n, err := w.Write([]byte(logLine(i)))
		if err != nil {
			t.Fatalf("Write(line %d): %v", i, err)
		}
		if want := len(logLine(i)); n != want {
			t.Fatalf("Write(line %d) wrote %d bytes, want %d", i, n, want)
		}
	}

	after, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat log file after writes: %v", err)
	}

	// 1. Rotation must be in-place: the path must still refer to the same file
	// (same inode / volume file id) and no rotated sibling may be created.
	if !os.SameFile(before, after) {
		t.Fatalf("log file inode changed (%v -> %v): rotation must truncate in place, never rename",
			before.Sys(), after.Sys())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read log dir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "app.log" {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("expected exactly one file app.log after in-place rotation, got %v", names)
	}

	// 2. The hard cap must actually be enforced. This is the assertion that
	// fails if rotateLocked() cannot read the file it opened (e.g. opened with
	// O_WRONLY): writes keep appending and the file grows without bound.
	if after.Size() > maxBytes {
		t.Fatalf("log file is %d bytes, exceeding max %d bytes: rotation did not happen",
			after.Size(), maxBytes)
	}

	// 3. The retained content must be complete lines only: a cut in the middle
	// of a line must drop the partial head instead of leaving a chopped line.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	if len(data) == 0 {
		t.Fatal("log file is empty after rotation, expected the tail to be kept")
	}
	full := regexp.MustCompile(`^line \d{5}: x{50}$`)
	got := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	for idx, ln := range got {
		if !full.MatchString(ln) {
			t.Fatalf("line %d is not a complete log line (%q); a partial line survived the cut", idx, ln)
		}
	}

	// 4. Oldest data is gone, newest data (including the line that triggered
	// the last rotation) survives.
	if strings.Contains(string(data), "line 00000") {
		t.Fatalf("oldest line is still present after rotation; the head was not trimmed")
	}
	if last := got[len(got)-1]; last != strings.TrimSuffix(logLine(lines-1), "\n") {
		t.Fatalf("last retained line = %q, want %q (the write that triggered rotation was lost)",
			last, strings.TrimSuffix(logLine(lines-1), "\n"))
	}

	// 5. Appending after rotation must continue in the very same file, with no
	// reopen required.
	mid, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat before post-rotation write: %v", err)
	}
	more := logLine(lines)
	if _, err := w.Write([]byte(more)); err != nil {
		t.Fatalf("Write after rotation: %v", err)
	}
	end, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat after post-rotation write: %v", err)
	}
	if !os.SameFile(mid, end) {
		t.Fatal("post-rotation write changed the inode: the writer must keep a single fd")
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatalf("read log file after post-rotation write: %v", err)
	}
	if !strings.HasSuffix(string(data), more) {
		t.Fatalf("post-rotation write is not visible at the end of the same file; tail=%q", tailString(string(data), 100))
	}
}

// TestRotatingFileWriterAccountsForExistingContent makes sure a writer opened
// on an already-large file counts the existing bytes, otherwise the cap is
// only enforced from the restart onwards.
func TestRotatingFileWriterAccountsForExistingContent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "existing.log")

	// Pre-fill the file with complete lines, well above the cap.
	var seed strings.Builder
	for i := 0; i < 100; i++ {
		seed.WriteString(logLine(i))
	}
	if err := os.WriteFile(path, []byte(seed.String()), 0o640); err != nil {
		t.Fatalf("seed log file: %v", err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat seeded log: %v", err)
	}

	const maxBytes = 1024
	w, err := NewRotatingFileWriterSize(path, maxBytes, 256)
	if err != nil {
		t.Fatalf("NewRotatingFileWriterSize: %v", err)
	}
	defer w.Close()

	if _, err := w.Write([]byte(logLine(999))); err != nil {
		t.Fatalf("Write after reopening existing file: %v", err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat log after rotation: %v", err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("inode changed while rotating a pre-existing log file")
	}
	if after.Size() > maxBytes {
		t.Fatalf("pre-existing log file not trimmed: size=%d max=%d", after.Size(), maxBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read trimmed log: %v", err)
	}
	if !strings.HasSuffix(string(data), logLine(999)) {
		t.Fatalf("line written after reopening is missing; tail=%q", tailString(string(data), 120))
	}
}

// TestRotatingFileWriterClosed checks the error path after Close.
func TestRotatingFileWriterClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "closed.log")
	w, err := NewRotatingFileWriterSize(path, 1024, 256)
	if err != nil {
		t.Fatalf("NewRotatingFileWriterSize: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("second Close must be a no-op, got %v", err)
	}
	if n, err := w.Write([]byte("late\n")); err == nil {
		t.Fatalf("Write after Close returned (%d, nil), want an error", n)
	}
}

// TestRotatingFileWriterCannotOpenBadPath checks constructor error handling.
func TestRotatingFileWriterCannotOpenBadPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "no-such-dir", "a.log")
	if _, err := NewRotatingFileWriterSize(path, 1024, 256); err == nil {
		t.Fatalf("expected an error opening %s", path)
	}
}

func tailString(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}
