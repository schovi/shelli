package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

type FileStorage struct {
	dataDir string
	mu      sync.RWMutex
}

func NewFileStorage(dataDir string) (*FileStorage, error) {
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	return &FileStorage{dataDir: dataDir}, nil
}

func (s *FileStorage) outputPath(session string) string {
	return filepath.Join(s.dataDir, session+".out")
}

func (s *FileStorage) metaPath(session string) string {
	return filepath.Join(s.dataDir, session+".meta")
}

func openSessionFile(path string, flags int) (*os.File, error) {
	file, err := os.OpenFile(path, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		file.Close()
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%q must be a regular file", path)
	}
	return file, nil
}

func (s *FileStorage) Append(session string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	f, err := openSessionFile(s.outputPath(session), os.O_APPEND|os.O_WRONLY|os.O_CREATE)
	if err != nil {
		return fmt.Errorf("open output file: %w", err)
	}
	defer f.Close()

	if _, err := f.Write(data); err != nil {
		return fmt.Errorf("write output: %w", err)
	}
	return nil
}

func (s *FileStorage) ReadFrom(session string, offset int64) ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	f, err := openSessionFile(s.outputPath(session), os.O_RDONLY)
	if err != nil {
		if os.IsNotExist(err) {
			return []byte{}, nil
		}
		return nil, fmt.Errorf("open output file: %w", err)
	}
	defer f.Close()

	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, fmt.Errorf("seek: %w", err)
	}

	data, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("read output: %w", err)
	}
	return data, nil
}

func (s *FileStorage) ReadAll(session string) ([]byte, error) {
	return s.ReadFrom(session, 0)
}

func (s *FileStorage) Size(session string) (int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	info, err := os.Lstat(s.outputPath(session))
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("stat output: %w", err)
	}
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("session output must be a regular file")
	}
	return info.Size(), nil
}

func (s *FileStorage) Buffered(session string) (int64, error) {
	return s.Size(session)
}

func (s *FileStorage) Clear(session string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	meta, err := s.loadMetaLocked(session)
	if err != nil {
		return err
	}

	f, err := openSessionFile(s.outputPath(session), os.O_WRONLY)
	if err == nil {
		err = f.Truncate(0)
		f.Close()
	}
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("truncate output: %w", err)
	}

	if meta.ReadPos == 0 && len(meta.Cursors) == 0 {
		return nil
	}
	meta.ReadPos = 0
	meta.Cursors = nil
	return s.saveMetaLocked(session, meta)
}

func (s *FileStorage) loadMetaLocked(session string) (*SessionMeta, error) {
	file, err := openSessionFile(s.metaPath(session), os.O_RDONLY)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("session %q not found", session)
		}
		return nil, fmt.Errorf("read meta: %w", err)
	}

	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, fmt.Errorf("read meta: %w", err)
	}

	var meta SessionMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return nil, fmt.Errorf("parse meta: %w", err)
	}
	return &meta, nil
}

func (s *FileStorage) Create(session string, meta *SessionMeta) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	outPath := s.outputPath(session)
	f, err := openSessionFile(outPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("session %q already exists", session)
		}
		return fmt.Errorf("create output file: %w", err)
	}
	if err := f.Close(); err != nil {
		return errors.Join(err, os.Remove(outPath))
	}
	if err := s.saveMetaLocked(session, meta); err != nil {
		return errors.Join(err, os.Remove(outPath))
	}
	return nil
}

func (s *FileStorage) Delete(session string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, path := range []string{s.outputPath(session), s.metaPath(session)} {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func (s *FileStorage) Exists(session string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()

	info, err := os.Lstat(s.metaPath(session))
	return err == nil && info.Mode().IsRegular()
}

func (s *FileStorage) LoadMeta(session string) (*SessionMeta, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.loadMetaLocked(session)
}

func (s *FileStorage) SaveMeta(session string, meta *SessionMeta) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveMetaLocked(session, meta)
}

func (s *FileStorage) saveMetaLocked(session string, meta *SessionMeta) error {
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal meta: %w", err)
	}

	file, err := os.CreateTemp(s.dataDir, ".meta-*")
	if err != nil {
		return fmt.Errorf("create temporary meta: %w", err)
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return fmt.Errorf("write meta: %w", err)
	}
	if err := os.Rename(file.Name(), s.metaPath(session)); err != nil {
		return fmt.Errorf("replace meta: %w", err)
	}
	return nil
}

func (s *FileStorage) UpdateMeta(session string, fn func(meta *SessionMeta)) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	meta, err := s.loadMetaLocked(session)
	if err != nil {
		return err
	}
	fn(meta)
	return s.saveMetaLocked(session, meta)
}

func (s *FileStorage) ListSessions() ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	entries, err := os.ReadDir(s.dataDir)
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, nil
		}
		return nil, fmt.Errorf("read data dir: %w", err)
	}

	sessionNames := make(map[string]struct{})
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		file := entry.Name()
		extension := filepath.Ext(file)
		if extension == ".meta" || extension == ".out" {
			sessionNames[strings.TrimSuffix(file, extension)] = struct{}{}
		}
	}
	sessions := make([]string, 0, len(sessionNames))
	for name := range sessionNames {
		sessions = append(sessions, name)
	}
	return sessions, nil
}
