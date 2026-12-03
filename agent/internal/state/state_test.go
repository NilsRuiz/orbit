package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// A first boot gets an idle state on the initial version, an epoch and sequence 1, saved
// at once: a restart keeps the same epoch (ADR-0015).
func TestLoadFirstBootCreatesAnEpoch(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Load("1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if st.Current != "1.0.0" || st.Phase != PhaseIdle || st.Epoch == "" || st.Seq != 1 {
		t.Fatalf("first boot state = %+v", st)
	}
	again, err := store.Load("9.9.9")
	if err != nil {
		t.Fatal(err)
	}
	if again != st {
		t.Errorf("after a restart: %+v, want %+v", again, st)
	}
}

// A state written by an agent before ADR-0015 keeps everything, and gains an epoch.
func TestLoadAddsAnEpochToAnOldState(t *testing.T) {
	dir := t.TempDir()
	old := State{Current: "1.2.0", Previous: "1.1.0", Phase: PhaseIdle, RolloutID: "r-3", LastFailed: "6.6.6"}
	b, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Load("1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	want := old
	want.Epoch, want.Seq = st.Epoch, 1
	if st.Epoch == "" || st != want {
		t.Errorf("state = %+v, want %+v with an epoch", st, want)
	}
}

// Two nodes (two state files) never share an epoch.
func TestEpochsDiffer(t *testing.T) {
	a, _ := NewStore(t.TempDir())
	b, _ := NewStore(t.TempDir())
	sa, err := a.Load("1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	sb, err := b.Load("1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if sa.Epoch == sb.Epoch {
		t.Errorf("same epoch %q for two state files", sa.Epoch)
	}
}
