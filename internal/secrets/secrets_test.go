package secrets

import (
	"errors"
	"testing"

	"github.com/zalando/go-keyring"
)

func TestVault(t *testing.T) {
	keyring.MockInit()
	defer keyring.MockRestore()
	v := New(t.TempDir())
	const secret = "segreto con \"virgolette\"\ne righe"
	ctx := t.Context()
	if err := v.Set(ctx, "esempio", secret); err != nil {
		t.Fatal(err)
	}
	s, err := v.Get(ctx, "esempio")
	if err != nil || s != secret {
		t.Fatal("lettura", err)
	}
	names, err := v.List(ctx)
	if err != nil || len(names) != 1 || names[0] != "esempio" {
		t.Fatal("elenco", err)
	}
	if err := v.Set(ctx, "x\ncomando", secret); err != ErrInput {
		t.Fatal(err)
	}
	if err = v.Remove(ctx, "esempio"); err != nil {
		t.Fatal(err)
	}
	if names, err = v.List(ctx); err != nil || len(names) != 0 {
		t.Fatal(err)
	}
	keyring.MockInitWithError(errors.New(secret))
	if err = v.Set(ctx, "esempio", secret); err != ErrVault {
		t.Fatal("errore non filtrato")
	}
}
