package main

import (
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

type Note struct {
	NoteName   string    `json:"noteName"`
	NoteValue  string    `json:"noteValue"`
	Updated    time.Time `json:"updated"`
	Persistent bool      `json:"persistent"`
	OneOff     bool      `json:"oneOff"`
}

var (
	ErrNotFound     = errors.New("note not found")
	ErrValueMissing = errors.New("noteValue is required when creating a note")
)

// Store keeps notes in an ordered slice (insertion order is preserved in the
// JSON file) and rewrites the whole file atomically after every mutation.
//
// Mutations are copy-on-write: the new slice is written to disk first and
// only becomes s.notes once the write succeeded, so memory never runs ahead
// of the file.
type Store struct {
	mu    sync.Mutex
	path  string
	notes []Note
	opts  Options          // defaults for optional note fields
	now   func() time.Time // system clock; swappable in tests
}

// storedNote is the on-disk shape. Optional fields are pointers so a note
// saved before the field existed can be told apart from an explicit false.
// The outer fields shadow Note's fields of the same JSON name.
type storedNote struct {
	Note
	Persistent *bool `json:"persistent"`
	OneOff     *bool `json:"oneOff"`
}

func OpenStore(path string, opts Options) (*Store, error) {
	s := &Store{path: path, opts: opts, now: func() time.Time { return time.Now().UTC() }}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		s.notes = []Note{}
		return s, nil
	case err != nil:
		return nil, err
	}
	var raw []storedNote
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, err
	}

	// Fill optional fields missing from older files with the configured
	// defaults, then write the file back so every field is explicit.
	s.notes = make([]Note, len(raw))
	filled := 0
	for i, r := range raw {
		n, missing := r.Note, false
		n.Persistent, missing = orDefault(r.Persistent, opts.Persistent.Default, missing)
		n.OneOff, missing = orDefault(r.OneOff, opts.OneOff.Default, missing)
		if missing {
			filled++
		}
		s.notes[i] = n
	}
	if filled > 0 {
		if err := s.persist(s.notes); err != nil {
			return nil, err
		}
		log.Printf("store: filled missing optional fields on %d note(s) with defaults", filled)
	}
	return s, nil
}

func orDefault(p *bool, def, missing bool) (bool, bool) {
	if p == nil {
		return def, true
	}
	return *p, missing
}

func (s *Store) indexOf(name string) int {
	return slices.IndexFunc(s.notes, func(n Note) bool { return n.NoteName == name })
}

// commit writes next to disk and, only if that succeeds, makes it current.
// Must be called with s.mu held.
func (s *Store) commit(next []Note) error {
	if err := s.persist(next); err != nil {
		return err
	}
	s.notes = next
	return nil
}

func (s *Store) persist(notes []Note) error {
	b, err := json.MarshalIndent(notes, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".notes-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after successful rename
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path)
}

// Normalize drops every non-persistent note where now - updated > ttl.
// Called before every request.
func (s *Store) Normalize(ttl time.Duration) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	kept := make([]Note, 0, len(s.notes))
	var removed []string
	for _, n := range s.notes {
		if !n.Persistent && now.Sub(n.Updated) > ttl {
			removed = append(removed, n.NoteName)
			continue
		}
		kept = append(kept, n)
	}
	if len(removed) == 0 {
		return nil, nil
	}
	return removed, s.commit(kept)
}

// List returns every note. With consume set, the one-off notes among them
// are deleted in the same critical section, so each is handed out once.
func (s *Store) List(consume bool) ([]Note, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.Clone(s.notes)
	isOneOff := func(n Note) bool { return n.OneOff }
	if consume && slices.ContainsFunc(s.notes, isOneOff) {
		if err := s.commit(slices.DeleteFunc(slices.Clone(s.notes), isOneOff)); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Get returns one note. With consume set, a one-off note is deleted as it
// is read.
func (s *Store) Get(name string, consume bool) (Note, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.indexOf(name)
	if i < 0 {
		return Note{}, ErrNotFound
	}
	n := s.notes[i]
	if consume && n.OneOff {
		if err := s.commit(slices.Delete(slices.Clone(s.notes), i, i+1)); err != nil {
			return Note{}, err
		}
	}
	return n, nil
}

// Upsert creates or updates a note. Nil fields keep the existing value;
// on create, value is required and the optional flags take their
// configured defaults. `updated` is always set to the server's current time.
func (s *Store) Upsert(name string, value *string, persistent, oneOff *bool) (Note, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	next := slices.Clone(s.notes)
	i := s.indexOf(name)
	created := i < 0
	if created {
		if value == nil {
			return Note{}, false, ErrValueMissing
		}
		next = append(next, Note{
			NoteName:   name,
			Persistent: s.opts.Persistent.Default,
			OneOff:     s.opts.OneOff.Default,
		})
		i = len(next) - 1
	}
	n := &next[i]
	if value != nil {
		n.NoteValue = *value
	}
	if persistent != nil {
		n.Persistent = *persistent
	}
	if oneOff != nil {
		n.OneOff = *oneOff
	}
	n.Updated = s.now()
	if err := s.commit(next); err != nil {
		return Note{}, false, err
	}
	return *n, created, nil
}

// Drop removes a note and returns what was removed.
func (s *Store) Drop(name string) (Note, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.indexOf(name)
	if i < 0 {
		return Note{}, ErrNotFound
	}
	n := s.notes[i]
	if err := s.commit(slices.Delete(slices.Clone(s.notes), i, i+1)); err != nil {
		return Note{}, err
	}
	return n, nil
}
