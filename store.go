package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// The store is the tool's own folder (~/.epubclean): backups of every
// overwritten book, the ledger of books already cleaned, and quarantine.
// The ledger lives here rather than inside the books because a marker
// inside a file could be forged by whoever made the file.

type ledgerEntry struct {
	Path string `json:"path"`
	Time string `json:"time"`
}

type ledgerFile struct {
	Version int                    `json:"version"`
	Cleaned map[string]ledgerEntry `json:"cleaned"`
}

type runItem struct {
	Path    string `json:"path"`
	Backup  string `json:"backup"`
	OrigSHA string `json:"orig_sha256"`
	NewSHA  string `json:"new_sha256"`
}

type runManifest struct {
	Run    string    `json:"run"`
	Undone bool      `json:"undone"`
	Items  []runItem `json:"items"`
}

type store struct {
	home   string
	ledger ledgerFile
}

func storeHome() (string, error) {
	if h := os.Getenv("EPUBCLEAN_HOME"); h != "" {
		return filepath.Abs(h)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".epubclean"), nil
}

// openStore reads the ledger. Nothing is created on disk until a write.
func openStore() (*store, error) {
	home, err := storeHome()
	if err != nil {
		return nil, err
	}
	s := &store{home: home, ledger: ledgerFile{Version: 1, Cleaned: map[string]ledgerEntry{}}}
	data, err := os.ReadFile(filepath.Join(home, "ledger.json"))
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &s.ledger); err != nil {
		return nil, fmt.Errorf("ledger.json is damaged: %w", err)
	}
	if s.ledger.Cleaned == nil {
		s.ledger.Cleaned = map[string]ledgerEntry{}
	}
	return s, nil
}

func (s *store) ensure() error {
	if err := os.MkdirAll(s.home, 0o700); err != nil {
		return err
	}
	return os.Chmod(s.home, 0o700)
}

func (s *store) saveLedger() error {
	if err := s.ensure(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s.ledger, "", " ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(s.home, "ledger.json"), data, 0o600)
}

func (s *store) known(sha string) bool { _, ok := s.ledger.Cleaned[sha]; return ok }

func (s *store) remember(sha, path string) {
	s.ledger.Cleaned[sha] = ledgerEntry{Path: path, Time: time.Now().UTC().Format(time.RFC3339)}
}

// newRun creates the backup folder for one run and returns its name.
func (s *store) newRun() (string, error) {
	if err := s.ensure(); err != nil {
		return "", err
	}
	base := time.Now().Format("20060102-150405")
	name := base
	for i := 2; ; i++ {
		err := os.MkdirAll(filepath.Join(s.home, "backups"), 0o700)
		if err != nil {
			return "", err
		}
		err = os.Mkdir(filepath.Join(s.home, "backups", name), 0o700)
		if err == nil {
			return name, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
		name = fmt.Sprintf("%s-%d", base, i)
	}
}

func (s *store) runDir(run string) string { return filepath.Join(s.home, "backups", run) }

func (s *store) saveManifest(m *runManifest) error {
	data, err := json.MarshalIndent(m, "", " ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(s.runDir(m.Run), "manifest.json"), data, 0o600)
}

func (s *store) loadManifest(run string) (*runManifest, error) {
	data, err := os.ReadFile(filepath.Join(s.runDir(run), "manifest.json"))
	if err != nil {
		return nil, err
	}
	var m runManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// runs lists run names, oldest first.
func (s *store) runs() []string {
	ents, err := os.ReadDir(filepath.Join(s.home, "backups"))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

func sha256hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func fileSHA(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// writeTemp writes data to a new temporary file in dir, flushed to disk.
func writeTemp(dir string, data []byte, mode os.FileMode) (string, error) {
	f, err := os.CreateTemp(dir, ".epubclean-*.tmp")
	if err != nil {
		return "", err
	}
	name := f.Name()
	fail := func(err error) (string, error) {
		f.Close()
		os.Remove(name)
		return "", err
	}
	if _, err := f.Write(data); err != nil {
		return fail(err)
	}
	if err := f.Chmod(mode); err != nil {
		return fail(err)
	}
	if err := f.Sync(); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		os.Remove(name)
		return "", err
	}
	return name, nil
}

// writeFileAtomic replaces path with data in a single rename.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := writeTemp(filepath.Dir(path), data, mode)
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// writeVerified writes data to a temporary file beside target and reads it
// back; the caller renames it into place.
func writeVerified(target string, data []byte, mode os.FileMode) (string, error) {
	tmp, err := writeTemp(filepath.Dir(target), data, mode)
	if err != nil {
		return "", err
	}
	got, err := fileSHA(tmp)
	if err != nil || got != sha256hex(data) {
		os.Remove(tmp)
		return "", errors.New("the written copy does not read back correctly")
	}
	return tmp, nil
}

// placeCopy copies data to dst (creating folders) and checks the result.
func placeCopy(dst string, data []byte, dirMode, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), dirMode); err != nil {
		return err
	}
	tmp, err := writeVerified(dst, data, mode)
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
