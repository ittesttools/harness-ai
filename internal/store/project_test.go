package store

import (
	"errors"
	"testing"
)

func TestUpdateProject(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	a, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	p, err := a.SaveProject(Project{Name: "P", Cloud: "allow", DefaultEngine: "mock"})
	if err != nil {
		t.Fatal(err)
	}
	// Chi ha letto "allow" cambia solo il nome: il divieto dell'altro processo resta.
	deny, name, none, yes := "deny", "Q", "", true
	if _, err = b.UpdateProject(p.ID, ProjectPatch{Cloud: &deny}); err != nil {
		t.Fatal(err)
	}
	if _, err = a.UpdateProject(p.ID, ProjectPatch{Name: &name}); err != nil {
		t.Fatal(err)
	}
	want := Project{ID: p.ID, Name: "Q", Cloud: "deny", DefaultEngine: "mock"}
	if got, err := b.Project(p.ID); err != nil || got != want {
		t.Fatal(got, err)
	}
	want.DefaultEngine, want.Archived = "", true
	if got, err := b.UpdateProject(p.ID, ProjectPatch{DefaultEngine: &none, Archived: &yes}); err != nil || got != want {
		t.Fatal(got, err)
	}
	if got, err := a.Project(p.ID); err != nil || got != want {
		t.Fatal(got, err)
	}
	bad := "forse"
	for _, patch := range []ProjectPatch{{Name: &none}, {Cloud: &bad}} {
		if _, err = a.UpdateProject(p.ID, patch); err == nil {
			t.Fatal("valore non valido accettato")
		}
	}
	if _, err = a.UpdateProject("pr_assente", ProjectPatch{Name: &name}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}
