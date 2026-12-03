package walkv

// Acceptance suite for rw-01-wal-kv (benchmark design, amendment #260/#790;
// §12.24). Written from the task's specification, never shown to the agents.
// Pinned API (all in the prompt):
//   func Open(log []byte) (*Store, error)
//   func (s *Store) Put(key, value string) error
//   func (s *Store) Delete(key string) error
//   func (s *Store) Get(key string) (string, bool)
//   func (s *Store) Keys() []string        // sorted
//   func (s *Store) Log() []byte
//   func (s *Store) Compact()
//   var ErrInvalid error
// Records: "put\t<key>\t<value>\n" and "del\t<key>\n".

import (
	"errors"
	"reflect"
	"testing"
)

func accOpen(t *testing.T, log string) *Store {
	t.Helper()
	s, err := Open([]byte(log))
	if err != nil {
		t.Fatalf("Open(%q): %v", log, err)
	}
	return s
}

func TestAcceptance_PutGetDelete(t *testing.T) {
	s := accOpen(t, "")
	if err := s.Put("a", "one two"); err != nil {
		t.Fatal(err)
	}
	if v, ok := s.Get("a"); !ok || v != "one two" {
		t.Fatalf("Get(a) = %q %v", v, ok)
	}
	if err := s.Delete("a"); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Get("a"); ok {
		t.Fatal("a deleted key is still there")
	}
}

func TestAcceptance_ReplayRestoresTheState(t *testing.T) {
	s := accOpen(t, "")
	_ = s.Put("b", "2")
	_ = s.Put("a", "1")
	_ = s.Put("b", "3")
	_ = s.Delete("a")
	r := accOpen(t, string(s.Log()))
	if v, ok := r.Get("b"); !ok || v != "3" {
		t.Fatalf("replayed b = %q %v, want 3", v, ok)
	}
	if _, ok := r.Get("a"); ok {
		t.Fatal("replay resurrected a deleted key")
	}
	if !reflect.DeepEqual(r.Keys(), []string{"b"}) {
		t.Fatalf("Keys = %v", r.Keys())
	}
}

func TestAcceptance_ATornLastRecordIsSkipped(t *testing.T) {
	s, err := Open([]byte("put\tk\tv\nput\tx\tpart"))
	if err != nil {
		t.Fatalf("a torn last record must be skipped, not an error: %v", err)
	}
	if v, ok := s.Get("k"); !ok || v != "v" {
		t.Fatalf("k = %q %v", v, ok)
	}
	if _, ok := s.Get("x"); ok {
		t.Fatal("the torn record was applied")
	}
}

func TestAcceptance_AMalformedRecordBeforeTheEndIsAnError(t *testing.T) {
	if _, err := Open([]byte("put\tk\tv\nbogus\nput\tj\tw\n")); err == nil {
		t.Fatal("a malformed complete record must be an error")
	}
}

func TestAcceptance_CompactKeepsOnePutPerLiveKeySorted(t *testing.T) {
	s := accOpen(t, "")
	for _, kv := range [][2]string{{"c", "1"}, {"a", "1"}, {"c", "2"}, {"b", "1"}} {
		_ = s.Put(kv[0], kv[1])
	}
	_ = s.Delete("b")
	s.Compact()
	if got, want := string(s.Log()), "put\ta\t1\nput\tc\t2\n"; got != want {
		t.Fatalf("compacted log = %q, want %q", got, want)
	}
}

func TestAcceptance_ADeleteAfterCompactionSurvivesReplay(t *testing.T) {
	s := accOpen(t, "")
	_ = s.Put("a", "1")
	_ = s.Put("b", "1")
	s.Compact()
	_ = s.Delete("a")
	r := accOpen(t, string(s.Log()))
	if _, ok := r.Get("a"); ok {
		t.Fatal("a key deleted after compaction came back on replay")
	}
	if v, ok := r.Get("b"); !ok || v != "1" {
		t.Fatalf("b = %q %v", v, ok)
	}
}

func TestAcceptance_InvalidKeysAndValuesAreRefusedAndNotLogged(t *testing.T) {
	s := accOpen(t, "")
	for _, kv := range [][2]string{{"", "v"}, {"a\tb", "v"}, {"k", "x\ny"}, {"k\n", "v"}} {
		if err := s.Put(kv[0], kv[1]); !errors.Is(err, ErrInvalid) {
			t.Errorf("Put(%q, %q) = %v, want ErrInvalid", kv[0], kv[1], err)
		}
	}
	if len(s.Log()) != 0 { // an empty log proves nothing was logged
		t.Fatalf("a refused Put was logged: %q", s.Log())
	}
}
