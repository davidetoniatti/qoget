// Package history remembers what has been downloaded, so that an album or track asked for
// twice is skipped the second time. One line per entry, "<kind>:<id>", in a plain text file
// that is safe to read, edit or delete by hand.
package history

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Store is the file of downloaded ids. A nil *Store remembers nothing and skips nothing.
type Store struct {
	path string
	seen map[string]bool
}

// Open reads the file at path. A missing file is an empty history.
func Open(path string) (*Store, error) {
	s := &Store{path: path, seen: map[string]bool{}}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("history: %w", err)
	}
	defer func() { _ = f.Close() }()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		if line := strings.TrimSpace(scanner.Text()); line != "" {
			s.seen[line] = true
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("history: read %s: %w", path, err)
	}
	return s, nil
}

// Has reports whether kind:id has been downloaded before.
func (s *Store) Has(kind, id string) bool {
	if s == nil {
		return false
	}
	return s.seen[key(kind, id)]
}

// Add records kind:id, appending to the file at once so an interrupted run keeps what it did.
func (s *Store) Add(kind, id string) error {
	if s == nil {
		return nil
	}
	k := key(kind, id)
	if s.seen[k] {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return fmt.Errorf("history: %w", err)
	}
	f, err := os.OpenFile(s.path, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return fmt.Errorf("history: %w", err)
	}
	line := k + "\n"
	if !atLineStart(f) {
		line = "\n" + line
	}
	_, err = f.WriteString(line)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("history: write %s: %w", s.path, err)
	}
	s.seen[k] = true
	return nil
}

// atLineStart reports whether what is appended to f starts a line of its own: an editor may
// have left the last one without its newline. When f cannot tell, the answer is no, since a
// blank line does no harm.
func atLineStart(f *os.File) bool {
	info, err := f.Stat()
	if err != nil {
		return false
	}
	if info.Size() == 0 {
		return true
	}
	last := make([]byte, 1)
	_, err = f.ReadAt(last, info.Size()-1)
	return err == nil && last[0] == '\n'
}

// Purge deletes the file. A history that never existed is already purged.
func Purge(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func key(kind, id string) string { return kind + ":" + id }
