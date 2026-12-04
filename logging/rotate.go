// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package logging

import (
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// ParseSize parses a Quarkus MemorySize: an integer with an optional K, M, G
// or T suffix (powers of 1024, case-insensitive); a plain number is bytes.
func ParseSize(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	mult := int64(1)
	if s != "" {
		switch s[len(s)-1] {
		case 'k', 'K':
			mult = 1 << 10
		case 'm', 'M':
			mult = 1 << 20
		case 'g', 'G':
			mult = 1 << 30
		case 't', 'T':
			mult = 1 << 40
		}
		if mult != 1 {
			s = s[:len(s)-1]
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 || s != strings.TrimLeft(s, "+-") {
		return 0, fmt.Errorf("invalid size %q: expected a positive integer with an optional K, M, G or T suffix", raw)
	}
	if n > math.MaxInt64/mult {
		return 0, fmt.Errorf("invalid size %q: too large", raw)
	}
	return n * mult, nil
}

// rotationErrors receives the rotation failures, one line each.
var rotationErrors io.Writer = os.Stderr

// RotatingFile is an append-only log file rotated by size like the JBoss
// SizeRotatingFileHandler: path.1 is the newest backup, path.N the oldest.
// With no backups it is never rotated. A failed rotation step is reported and
// writing continues; a failed reopen is retried on the next Write.
type RotatingFile struct {
	path    string
	maxSize int64
	backups int

	mu     sync.Mutex
	f      *os.File
	size   int64
	closed bool
}

// OpenRotatingFile creates the parent directories (0755) and opens path for append (0640).
func OpenRotatingFile(path string, maxSize int64, backups int) (*RotatingFile, error) {
	rf := &RotatingFile{path: path, maxSize: maxSize, backups: backups}
	if err := rf.open(); err != nil {
		return nil, err
	}
	return rf, nil
}

func (r *RotatingFile) open() error {
	if err := os.MkdirAll(filepath.Dir(r.path), 0o755); err != nil {
		return fmt.Errorf("cannot create the directory of log file %q: %w", r.path, err)
	}
	flags := os.O_WRONLY | os.O_CREATE | os.O_APPEND
	f, err := os.OpenFile(r.path, flags, 0o640)
	if err != nil {
		return fmt.Errorf("cannot open log file %q: %w", r.path, err)
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("cannot stat log file %q: %w", r.path, err)
	}
	r.f, r.size = f, st.Size()
	return nil
}

func (r *RotatingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return 0, os.ErrClosed
	}
	if r.f == nil {
		if err := r.open(); err != nil {
			return 0, err
		}
	}
	if r.backups > 0 && r.size > 0 && r.size+int64(len(p)) > r.maxSize {
		if err := r.rotate(); err != nil {
			return 0, err
		}
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

func (r *RotatingFile) rotate() error {
	_ = r.f.Close()
	r.f = nil
	for i := r.backups - 1; i >= 1; i-- {
		r.rename(r.backupName(i), r.backupName(i+1))
	}
	r.rename(r.path, r.backupName(1))
	if err := r.open(); err != nil {
		fmt.Fprintf(rotationErrors, "log rotation of %s: %v\n", r.path, err)
		return err
	}
	return nil
}

func (r *RotatingFile) rename(from, to string) {
	if err := os.Rename(from, to); err != nil && !os.IsNotExist(err) {
		fmt.Fprintf(rotationErrors, "log rotation of %s: %v\n", r.path, err)
	}
}

func (r *RotatingFile) backupName(i int) string {
	return r.path + "." + strconv.Itoa(i)
}

// Close closes the file; later writes fail.
func (r *RotatingFile) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	if r.f == nil {
		return nil
	}
	err := r.f.Close()
	r.f = nil
	return err
}
